package middleware

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/requester/middleware/mocks"
)

func TestMaxConcurrentHandler(t *testing.T) {
	var concurrentCount atomic.Int32
	rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
		c := concurrentCount.Add(1)
		t.Logf("concurrent: %d", c)
		assert.LessOrEqual(t, c, int32(8))
		defer func() {
			concurrentCount.Add(-1)
		}()
		resp := &http.Response{StatusCode: 201}
		time.Sleep(time.Millisecond * time.Duration(rand.Intn(100))) // nolint
		return resp, nil
	}}

	req, err := http.NewRequest("GET", "http://example.com/blah", http.NoBody)
	require.NoError(t, err)

	h := MaxConcurrent(8)

	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := h(rmock).RoundTrip(req)
			assert.NoError(t, err)
			assert.Equal(t, 201, resp.StatusCode)
		}()
	}
	wg.Wait()

	assert.Equal(t, 100, rmock.Calls())
}

// canceledContext is canceled, and its parent is not
type canceledContext struct{ context.Context }

func (canceledContext) Err() error { return context.Canceled }

func (canceledContext) Done() <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}

func TestMaxConcurrent_Advanced(t *testing.T) {

	t.Run("context cancellation", func(t *testing.T) {
		var active atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			active.Add(1)
			defer active.Add(-1)

			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(100 * time.Millisecond):
				return &http.Response{StatusCode: 200}, nil
			}
		}}

		h := MaxConcurrent(2)
		wrapped := h(rmock)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		var wg sync.WaitGroup
		for range 5 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := http.NewRequestWithContext(ctx, "GET", "http://example.com/blah", http.NoBody)
				_, err := wrapped.RoundTrip(req)
				assert.Error(t, err)
				assert.ErrorIs(t, err, context.DeadlineExceeded)
			}()
		}
		wg.Wait()

		assert.LessOrEqual(t, active.Load(), int32(2))
	})

	t.Run("context canceled while waiting", func(t *testing.T) {
		started, release := make(chan struct{}, 2), make(chan struct{})
		rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
			started <- struct{}{}
			<-release
			return &http.Response{StatusCode: 200}, nil
		}}
		wrapped := MaxConcurrent(1)(rmock)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("GET", "http://example.com/first", http.NoBody)
			_, err := wrapped.RoundTrip(req)
			assert.NoError(t, err)
		}()
		<-started

		do := func(ctx context.Context) error {
			body := &closeRecorder{Reader: strings.NewReader("body")}
			req, err := http.NewRequestWithContext(ctx, "POST", "http://example.com/second", body)
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() {
				client := http.Client{Transport: wrapped}
				_, err := client.Do(req)
				done <- err
			}()
			select {
			case err := <-done:
				assert.True(t, body.closed.Load(), "body closed")
				return err
			case <-time.After(5 * time.Second):
				return errors.New("the request still waits after its context is done")
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		err := do(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		var urlErr *url.Error
		require.ErrorAs(t, err, &urlErr)
		assert.True(t, urlErr.Timeout(), "reported as a timeout")

		cause := errors.New("some cause")
		ctxCause, cancelCause := context.WithCancelCause(context.Background())
		cancelCause(cause)
		require.ErrorIs(t, do(ctxCause), cause)

		ctxParent, cancelParent := context.WithCancel(context.Background())
		defer cancelParent()
		require.ErrorIs(t, do(canceledContext{ctxParent}), context.Canceled)

		close(release)
		wg.Wait()
		assert.Equal(t, 1, rmock.Calls())
	})

	t.Run("stress test", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping stress test in short mode")
		}

		var (
			active atomic.Int32
			errs   atomic.Int32
		)

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			assert.LessOrEqual(t, active.Add(1), int32(5), "should never exceed max concurrent")
			defer active.Add(-1)

			// random delay and random errors
			time.Sleep(time.Duration(rand.Intn(20)) * time.Millisecond) //nolint:gosec // no need for secure random here

			if rand.Float32() < 0.1 { //nolint:gosec // no need for secure random here
				// 10% error rate
				errs.Add(1)
				return nil, errors.New("random error")
			}

			return &http.Response{StatusCode: 200}, nil
		}}

		h := MaxConcurrent(5)
		wrapped := h(rmock)

		var wg sync.WaitGroup
		for range 100 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := http.NewRequest("GET", "http://example.com/blah", http.NoBody)
				_, _ = wrapped.RoundTrip(req)
			}()
		}
		wg.Wait()

		t.Logf("errors encountered: %d", errs.Load())
	})
}
