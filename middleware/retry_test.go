package middleware

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/requester/middleware/mocks"
)

func TestRetry_BasicBehavior(t *testing.T) {
	t.Run("retries on network error", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count < 3 {
				return nil, errors.New("network error")
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(3), atomic.LoadInt32(&attemptCount))
	})

	t.Run("retries on 5xx status by default", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count < 3 {
				return &http.Response{StatusCode: 503}, nil
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(3), atomic.LoadInt32(&attemptCount))
	})

	t.Run("no retry on 4xx by default", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			atomic.AddInt32(&attemptCount, 1)
			return &http.Response{StatusCode: 404}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 404, resp.StatusCode)
		assert.Equal(t, int32(1), atomic.LoadInt32(&attemptCount))
	})

	t.Run("fails with error after max attempts", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			atomic.AddInt32(&attemptCount, 1)
			return nil, errors.New("persistent network error")
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		assert.Nil(t, resp)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "retry: transport error after 3 attempts")
		assert.Equal(t, int32(3), atomic.LoadInt32(&attemptCount))
	})

	t.Run("sends once with attempts below 1", func(t *testing.T) {
		for _, attempts := range []int{0, -1} {
			rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 503}, nil
			}}
			req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
			require.NoError(t, err)

			resp, err := Retry(attempts, time.Millisecond)(rmock).RoundTrip(req)
			require.NoError(t, err)
			require.NotNil(t, resp, "attempts %d", attempts)
			assert.Equal(t, 503, resp.StatusCode)
			assert.Equal(t, 1, rmock.Calls())
		}
	})

	t.Run("respects request context cancellation", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			atomic.AddInt32(&attemptCount, 1)
			return nil, errors.New("network failure")
		}}

		ctx, cancel := context.WithCancel(context.Background())
		req, err := http.NewRequestWithContext(ctx, "GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		h := Retry(5, 50*time.Millisecond)(rmock)

		// cancel request after first attempt
		time.AfterFunc(20*time.Millisecond, cancel)

		_, err = h.RoundTrip(req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "context canceled")
		assert.Equal(t, int32(1), atomic.LoadInt32(&attemptCount), "should stop retrying after context cancellation")
	})
}

func TestRetry_BackoffStrategies(t *testing.T) {
	tests := []struct {
		name        string
		backoff     BackoffType
		minDuration time.Duration
		maxDuration time.Duration
	}{
		{
			name:        "constant backoff",
			backoff:     BackoffConstant,
			minDuration: 3 * time.Millisecond,  // 1ms * 3
			maxDuration: 15 * time.Millisecond, // increased buffer for CI environments
		},
		{
			name:        "linear backoff",
			backoff:     BackoffLinear,
			minDuration: 6 * time.Millisecond,  // 1ms + 2ms + 3ms
			maxDuration: 20 * time.Millisecond, // increased buffer for CI environments
		},
		{
			name:        "exponential backoff",
			backoff:     BackoffExponential,
			minDuration: 7 * time.Millisecond,  // 1ms + 2ms + 4ms
			maxDuration: 25 * time.Millisecond, // increased buffer for CI environments
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var attemptCount int32
			rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
				count := atomic.AddInt32(&attemptCount, 1)
				if count < 4 {
					return &http.Response{StatusCode: 503}, nil
				}
				return &http.Response{StatusCode: 200}, nil
			}}

			start := time.Now()
			h := Retry(4, time.Millisecond, RetryWithBackoff(tt.backoff))(rmock)
			req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
			require.NoError(t, err)

			resp, err := h.RoundTrip(req)
			duration := time.Since(start)

			require.NoError(t, err)
			assert.Equal(t, 200, resp.StatusCode)
			assert.Equal(t, int32(4), atomic.LoadInt32(&attemptCount))
			assert.GreaterOrEqual(t, duration, tt.minDuration)
			assert.LessOrEqual(t, duration, tt.maxDuration)
		})
	}

	t.Run("max delay limits backoff", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			atomic.AddInt32(&attemptCount, 1)
			return &http.Response{StatusCode: 503}, nil
		}}

		start := time.Now()
		h := Retry(3, 10*time.Millisecond,
			RetryMaxDelay(15*time.Millisecond),
			RetryWithBackoff(BackoffExponential),
		)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		_, _ = h.RoundTrip(req)
		duration := time.Since(start)

		// with exponential backoff and 10ms initial delay, without max delay
		// it would be 10ms + 20ms + 40ms = 70ms, but with max delay of 15ms
		// it should be 10ms + 15ms + 15ms = 40ms
		assert.Less(t, duration, 50*time.Millisecond)
	})

	t.Run("jitter factor affects delay", func(t *testing.T) {
		var callTimes []time.Time
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			callTimes = append(callTimes, time.Now())
			return &http.Response{StatusCode: 503}, nil
		}}

		h := Retry(3, 10*time.Millisecond,
			RetryWithJitter(0.5),
			RetryWithBackoff(BackoffConstant),
		)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		_, _ = h.RoundTrip(req)

		require.Greater(t, len(callTimes), 2)
		delay1 := callTimes[1].Sub(callTimes[0])
		delay2 := callTimes[2].Sub(callTimes[1])
		// with 0.5 jitter and 10ms delay, delays should be different
		assert.NotEqual(t, delay1, delay2)
		// but both should be in range 5ms-15ms (10ms ±50%)
		assert.Greater(t, delay1, 5*time.Millisecond)
		assert.Less(t, delay1, 15*time.Millisecond)
		assert.Greater(t, delay2, 5*time.Millisecond)
		assert.Less(t, delay2, 15*time.Millisecond)
	})

	t.Run("verifies retry actually introduces delay", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count < 4 {
				return &http.Response{StatusCode: 503}, nil
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		start := time.Now()
		h := Retry(4, 5*time.Millisecond, RetryWithBackoff(BackoffExponential))(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		duration := time.Since(start)

		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(4), atomic.LoadInt32(&attemptCount))

		// expected delay: 5ms + 10ms + 20ms = 35ms (exponential backoff)
		expectedMin := 30 * time.Millisecond
		expectedMax := 60 * time.Millisecond // increased buffer for CI environments

		assert.Greater(t, duration, expectedMin, "retries should introduce actual delay")
		assert.LessOrEqual(t, duration, expectedMax, "delay should not exceed expected range")
	})
}

func TestRetry_RequestBodyHandling(t *testing.T) {
	t.Run("POST request with body retries correctly", func(t *testing.T) {
		var attemptCount int32
		expectedBody := "test request body"

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)

			// read and verify the body content
			bodyBytes, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			assert.Equal(t, expectedBody, string(bodyBytes), "body should be available on attempt %d", count)

			if count < 3 {
				return &http.Response{StatusCode: 503}, nil
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		body := strings.NewReader(expectedBody)
		req, err := http.NewRequest("POST", "http://example.com/", body)
		require.NoError(t, err)

		// http.NewRequest automatically sets GetBody for common body types like strings.Reader
		// let's verify this
		assert.NotNil(t, req.GetBody, "GetBody should be automatically set by http.NewRequest for strings.Reader")

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(3), atomic.LoadInt32(&attemptCount))
	})

	t.Run("PUT request with GetBody function retries correctly", func(t *testing.T) {
		var attemptCount int32
		expectedBody := "test request body with GetBody"

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)

			// read and verify the body content
			bodyBytes, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			assert.Equal(t, expectedBody, string(bodyBytes), "body should be available on attempt %d", count)

			if count < 3 {
				return &http.Response{StatusCode: 502}, nil
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("PUT", "http://example.com/", strings.NewReader(expectedBody))
		require.NoError(t, err)

		// set GetBody function for proper retry handling
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(expectedBody)), nil
		}

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(3), atomic.LoadInt32(&attemptCount))
	})

	t.Run("request without GetBody doesn't retry by default", func(t *testing.T) {
		var attemptCount int32
		expectedBody := "test request body"

		customReader := io.NopCloser(strings.NewReader(expectedBody))

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)

			// read the body content
			bodyBytes, err := io.ReadAll(r.Body)
			require.NoError(t, err)

			if count == 1 {
				assert.Equal(t, expectedBody, string(bodyBytes))
			} else {
				// should not retry when buffering disabled
				t.Error("unexpected retry when buffering is disabled")
			}

			return &http.Response{StatusCode: 503}, nil
		}}

		// default - buffering disabled
		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("POST", "http://example.com/", customReader)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 503, resp.StatusCode)
		assert.Equal(t, int32(1), atomic.LoadInt32(&attemptCount), "should only attempt once when buffering disabled")
	})

	t.Run("request without GetBody buffers when enabled", func(t *testing.T) {
		var attemptCount int32
		expectedBody := "test request body"

		// custom reader that doesn't get GetBody automatically
		customReader := io.NopCloser(strings.NewReader(expectedBody))

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)

			// read the body content
			bodyBytes, err := io.ReadAll(r.Body)
			require.NoError(t, err)

			// with auto-buffering, body should be available on all attempts
			assert.Equal(t, expectedBody, string(bodyBytes), "body should be available on attempt %d", count)

			if count < 3 {
				return &http.Response{StatusCode: 503}, nil
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond, RetryBufferBodies(true))(rmock)
		req, err := http.NewRequest("POST", "http://example.com/", customReader)
		require.NoError(t, err)

		// verify GetBody is nil for custom reader
		assert.Nil(t, req.GetBody, "GetBody should be nil for custom io.ReadCloser")

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(3), atomic.LoadInt32(&attemptCount))
	})

	t.Run("request with disabled buffering doesn't retry", func(t *testing.T) {
		var attemptCount int32
		expectedBody := "test request body"

		// custom reader that doesn't get GetBody automatically
		customReader := io.NopCloser(strings.NewReader(expectedBody))

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)

			// read the body content
			bodyBytes, err := io.ReadAll(r.Body)
			require.NoError(t, err)

			if count == 1 {
				// first and only attempt should have the body
				assert.Equal(t, expectedBody, string(bodyBytes))
			} else {
				t.Error("unexpected retry when buffering is disabled")
			}

			return &http.Response{StatusCode: 503}, nil
		}}

		h := Retry(3, time.Millisecond, RetryBufferBodies(false))(rmock)
		req, err := http.NewRequest("POST", "http://example.com/", customReader)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 503, resp.StatusCode)
		assert.Equal(t, int32(1), atomic.LoadInt32(&attemptCount), "should only attempt once when buffering disabled")
	})

	t.Run("request body exceeding max buffer size fails when buffering enabled", func(t *testing.T) {
		var attemptCount int32
		largeBody := strings.Repeat("x", 513) // just over 512 bytes

		customReader := io.NopCloser(strings.NewReader(largeBody))

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			atomic.AddInt32(&attemptCount, 1)
			return &http.Response{StatusCode: 503}, nil
		}}

		// enable buffering with max size of 512 bytes
		h := Retry(3, time.Millisecond, RetryBufferBodies(true), RetryMaxBufferSize(512))(rmock)
		req, err := http.NewRequest("POST", "http://example.com/", customReader)
		require.NoError(t, err)

		_, err = h.RoundTrip(req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "request body too large")
		assert.Contains(t, err.Error(), "513 bytes exceeds 512 byte limit")
		assert.Equal(t, int32(0), atomic.LoadInt32(&attemptCount), "should not attempt request when body too large")
	})

	t.Run("max buffer size without a limit keeps the whole body", func(t *testing.T) {
		var bodies []string
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			bodies = append(bodies, string(body))
			return &http.Response{StatusCode: 503}, nil
		}}
		req, err := http.NewRequest("POST", "http://example.com/", io.MultiReader(strings.NewReader("test body")))
		require.NoError(t, err)

		h := Retry(2, time.Millisecond, RetryBufferBodies(true), RetryMaxBufferSize(math.MaxInt64))(rmock)
		_, err = h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, []string{"test body", "test body"}, bodies)
	})

	t.Run("cancelled request is not buffered", func(t *testing.T) {
		rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200}, nil
		}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		body := &closeRecorder{Reader: iotest.ErrReader(errors.New("body was read"))}
		req, err := http.NewRequestWithContext(ctx, "POST", "http://example.com/", body)
		require.NoError(t, err)

		_, err = Retry(3, time.Millisecond, RetryBufferBodies(true))(rmock).RoundTrip(req)
		require.EqualError(t, err, "retry: context error: context canceled")
		assert.Equal(t, 0, rmock.Calls())
		assert.True(t, body.closed.Load())
	})

	t.Run("request body at max buffer size succeeds", func(t *testing.T) {
		var attemptCount int32
		bodyContent := strings.Repeat("x", 512) // exactly 512 bytes

		customReader := io.NopCloser(strings.NewReader(bodyContent))

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)

			// verify body is available on all attempts
			bodyBytes, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			assert.Equal(t, bodyContent, string(bodyBytes))

			if count < 2 {
				return &http.Response{StatusCode: 503}, nil
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond, RetryBufferBodies(true), RetryMaxBufferSize(512))(rmock)
		req, err := http.NewRequest("POST", "http://example.com/", customReader)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(2), atomic.LoadInt32(&attemptCount))
	})
}

func TestRetry_ClosesUnsentBody(t *testing.T) {
	rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200}, nil
	}}

	t.Run("context cancelled before the first attempt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		body := &closeRecorder{Reader: strings.NewReader("test body")}
		req, err := http.NewRequestWithContext(ctx, "POST", "http://example.com/", body)
		require.NoError(t, err)

		_, err = Retry(3, time.Millisecond)(rmock).RoundTrip(req)
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 0, rmock.Calls())
		assert.True(t, body.closed.Load())
	})

	t.Run("sent body is not closed again when context is cancelled between attempts", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		body := &closeCounter{Reader: strings.NewReader("test body")}
		sender := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			cancel()
			return nil, errors.Join(errors.New("network error"), r.Body.Close())
		}}
		req, err := http.NewRequestWithContext(ctx, "POST", "http://example.com/", body)
		require.NoError(t, err)
		req.GetBody = func() (io.ReadCloser, error) { return body, nil }

		_, err = Retry(3, time.Millisecond)(sender).RoundTrip(req)
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, sender.Calls())
		assert.Equal(t, 1, body.closes)
	})

	t.Run("buffering failed", func(t *testing.T) {
		body := &closeRecorder{Reader: iotest.ErrReader(errors.New("broken body"))}
		req, err := http.NewRequest("POST", "http://example.com/", body)
		require.NoError(t, err)

		_, err = Retry(3, time.Millisecond, RetryBufferBodies(true))(rmock).RoundTrip(req)
		require.EqualError(t, err, "retry: failed to read request body: broken body")
		assert.Equal(t, 0, rmock.Calls())
		assert.True(t, body.closed.Load())
	})
}

type closeCounter struct {
	io.Reader
	closes int
}

func (c *closeCounter) Close() error {
	c.closes++
	return nil
}

func TestRetry_RetryConditions(t *testing.T) {
	t.Run("retry specific codes", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count < 3 {
				return &http.Response{StatusCode: 418}, nil // teapot error
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond, RetryOnCodes(418))(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.Equal(t, int32(3), atomic.LoadInt32(&attemptCount))
	})

	t.Run("exclude codes from retry", func(t *testing.T) {
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count < 3 {
				return &http.Response{StatusCode: 404}, nil
			}
			return &http.Response{StatusCode: 200}, nil
		}}

		h := Retry(3, time.Millisecond, RetryExcludeCodes(503, 404))(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 404, resp.StatusCode)
		assert.Equal(t, int32(1), atomic.LoadInt32(&attemptCount))
	})

	t.Run("exclude codes retries failed statuses only", func(t *testing.T) {
		tests := []struct {
			status, calls int
		}{
			{status: 200, calls: 1},
			{status: 201, calls: 1},
			{status: 304, calls: 1},
			{status: 399, calls: 1},
			{status: 400, calls: 3},
			{status: 404, calls: 1},
			{status: 429, calls: 3},
			{status: 503, calls: 3},
		}
		for _, tt := range tests {
			t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
				rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: tt.status}, nil
				}}
				req, err := http.NewRequest("POST", "http://example.com/", strings.NewReader("test body"))
				require.NoError(t, err)

				resp, err := Retry(3, time.Millisecond, RetryExcludeCodes(404, 401))(rmock).RoundTrip(req)
				require.NoError(t, err)
				assert.Equal(t, tt.status, resp.StatusCode)
				assert.Equal(t, tt.calls, rmock.Calls())
			})
		}
	})

	t.Run("cannot use both include and exclude codes", func(t *testing.T) {
		assert.Panics(t, func() {
			rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200}, nil
			}}
			_ = Retry(3, time.Millisecond,
				RetryOnCodes(503),
				RetryExcludeCodes(404),
			)(rmock)
		})
	})
}

type closeRecorder struct {
	io.Reader
	closed atomic.Bool
}

func (c *closeRecorder) Close() error {
	c.closed.Store(true)
	return nil
}

// retried responses were dropped without closing the body, leaking a connection each
func TestRetry_DiscardedResponses(t *testing.T) {
	newBodies := func(n int) []*closeRecorder {
		res := make([]*closeRecorder, n)
		for i := range res {
			res[i] = &closeRecorder{Reader: strings.NewReader("body")}
		}
		return res
	}

	t.Run("closes retried status responses and leaves the returned one open", func(t *testing.T) {
		bodies := newBodies(3)
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count < 3 {
				return &http.Response{StatusCode: 502, Body: bodies[count-1]}, nil
			}
			return &http.Response{StatusCode: 200, Body: bodies[count-1]}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.True(t, bodies[0].closed.Load(), "first retried response should be closed")
		assert.True(t, bodies[1].closed.Load(), "second retried response should be closed")
		assert.False(t, bodies[2].closed.Load(), "returned response should stay open")
	})

	t.Run("closes response returned together with a transport error", func(t *testing.T) {
		bodies := newBodies(2)
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count < 2 {
				return &http.Response{StatusCode: 502, Body: bodies[count-1]}, errors.New("network error")
			}
			return &http.Response{StatusCode: 200, Body: bodies[count-1]}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
		assert.True(t, bodies[0].closed.Load(), "response dropped after transport error should be closed")
		assert.False(t, bodies[1].closed.Load(), "returned response should stay open")
	})

	t.Run("closes the last response returned with an error", func(t *testing.T) {
		bodies := newBodies(2)
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			if count == 1 {
				return nil, errors.New("network error")
			}
			return &http.Response{StatusCode: 503, Body: bodies[count-2]}, nil
		}}

		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := Retry(3, time.Millisecond)(rmock).RoundTrip(req)
		require.EqualError(t, err, "retry: transport error after 3 attempts: network error")
		assert.Equal(t, 503, resp.StatusCode)
		assert.True(t, bodies[0].closed.Load(), "retried response should be closed")
		assert.True(t, bodies[1].closed.Load(), "response returned with an error should be closed")
	})

	t.Run("leaves the last response open when attempts are exhausted", func(t *testing.T) {
		bodies := newBodies(3)
		var attemptCount int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			count := atomic.AddInt32(&attemptCount, 1)
			return &http.Response{StatusCode: 503, Body: bodies[count-1]}, nil
		}}

		h := Retry(3, time.Millisecond)(rmock)
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, 503, resp.StatusCode)
		assert.True(t, bodies[0].closed.Load(), "first retried response should be closed")
		assert.True(t, bodies[1].closed.Load(), "second retried response should be closed")
		assert.False(t, bodies[2].closed.Load(), "last response is returned to the caller and should stay open")

		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		assert.Equal(t, "body", string(data))
	})

	t.Run("closes retried response when context is cancelled during delay", func(t *testing.T) {
		bodies := newBodies(1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			time.AfterFunc(20*time.Millisecond, cancel)
			return &http.Response{StatusCode: 503, Body: bodies[0]}, nil
		}}

		req, err := http.NewRequestWithContext(ctx, "GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		h := Retry(5, 200*time.Millisecond, RetryWithJitter(0))(rmock)

		_, err = h.RoundTrip(req)
		require.ErrorIs(t, err, context.Canceled)
		assert.True(t, bodies[0].closed.Load(), "retried response should be closed before the delay")
	})

	t.Run("releases connections of retried responses", func(t *testing.T) {
		var calls, opened, closed atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1)%3 != 0 {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, "upstream down")
				return
			}
			_, _ = io.WriteString(w, "ok")
		}))
		srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew {
				opened.Add(1)
			}
			if s == http.StateClosed {
				closed.Add(1)
			}
		}
		srv.Start()
		defer srv.Close()

		transport := &http.Transport{}
		h := Retry(3, time.Millisecond)(transport)

		for range 5 {
			req, err := http.NewRequest("GET", srv.URL, http.NoBody)
			require.NoError(t, err)
			resp, err := h.RoundTrip(req)
			require.NoError(t, err)
			assert.Equal(t, 200, resp.StatusCode)
			_, err = io.Copy(io.Discard, resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
		}

		assert.Equal(t, int32(15), calls.Load())
		transport.CloseIdleConnections()
		assert.Eventually(t, func() bool { return opened.Load() == closed.Load() }, time.Second, 10*time.Millisecond,
			"every connection should be idle and closed, none held by a retried response")
	})
}

// the exponential delay overflowed, and Retry sent the attempts after that without a pause
func TestRetry_DelayAfterManyAttempts(t *testing.T) {
	tests := []struct {
		name    string
		backoff BackoffType
		initial time.Duration
		capped  int // first attempt with the maximum delay, 0 for none
	}{
		{name: "exponential", backoff: BackoffExponential, initial: 100 * time.Millisecond, capped: 10},
		{name: "exponential from a nanosecond", backoff: BackoffExponential, initial: 1, capped: 36},
		{name: "exponential without a delay", backoff: BackoffExponential},
		{name: "linear", backoff: BackoffLinear, initial: 100 * time.Millisecond, capped: 300},
		{name: "constant", backoff: BackoffConstant, initial: time.Minute, capped: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, ok := Retry(3, tt.initial, RetryWithBackoff(tt.backoff), RetryWithJitter(0))(nil).(*RetryMiddleware)
			require.True(t, ok)
			assert.Equal(t, min(tt.initial, h.maxDelay), h.calcDelay(1))
			var prev time.Duration
			for attempt := 1; attempt <= 2000; attempt++ {
				delay := h.calcDelay(attempt)
				require.GreaterOrEqual(t, delay, prev, "attempt %d", attempt)
				require.Equal(t, tt.capped > 0 && attempt >= tt.capped, delay == h.maxDelay, "attempt %d, delay %v", attempt, delay)
				prev = delay
			}
		})
	}
}
