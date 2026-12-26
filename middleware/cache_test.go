package middleware

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/requester/middleware/mocks"
)

func TestCache_BasicCaching(t *testing.T) {
	t.Run("caches GET request", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"X-Test": []string{"value"}},
				Body:       io.NopCloser(strings.NewReader("response body")),
			}, nil
		}}

		h := Cache()(rmock)
		req, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)

		// first request - cache miss
		resp1, err := h.RoundTrip(req)
		require.NoError(t, err)
		body1, err := io.ReadAll(resp1.Body)
		require.NoError(t, err)
		_ = resp1.Body.Close()

		// second request - should be cached
		resp2, err := h.RoundTrip(req)
		require.NoError(t, err)
		body2, err := io.ReadAll(resp2.Body)
		require.NoError(t, err)
		_ = resp2.Body.Close()

		assert.Equal(t, int32(1), requestCount.Load())
		assert.Equal(t, 200, resp1.StatusCode)
		assert.Equal(t, 200, resp2.StatusCode)
		assert.Equal(t, "response body", string(body1))
		assert.Equal(t, "response body", string(body2))
		assert.Equal(t, "value", resp1.Header.Get("X-Test"))
		assert.Equal(t, "value", resp2.Header.Get("X-Test"))
	})

	t.Run("does not cache POST by default", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader("response body")),
			}, nil
		}}

		h := Cache()(rmock)
		req, err := http.NewRequest(http.MethodPost, "http://example.com/", http.NoBody)
		require.NoError(t, err)

		// make two requests
		_, err = h.RoundTrip(req)
		require.NoError(t, err)
		_, err = h.RoundTrip(req)
		require.NoError(t, err)

		assert.Equal(t, int32(2), requestCount.Load())
	})

	t.Run("does not cache non-200 by default", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 404,
				Body:       io.NopCloser(strings.NewReader("not found")),
			}, nil
		}}

		h := Cache()(rmock)
		req, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)

		// make two requests
		_, err = h.RoundTrip(req)
		require.NoError(t, err)
		_, err = h.RoundTrip(req)
		require.NoError(t, err)

		assert.Equal(t, int32(2), requestCount.Load())
	})
}

func TestCache_Options(t *testing.T) {

	t.Run("respects TTL", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader("response body")),
			}, nil
		}}

		h := Cache(CacheTTL(50 * time.Millisecond))(rmock)
		req, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)

		// first request
		_, err = h.RoundTrip(req)
		require.NoError(t, err)

		// second request - should be cached
		_, err = h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, int32(1), requestCount.Load())

		// wait for TTL to expire
		time.Sleep(100 * time.Millisecond)

		// third request - should hit the backend
		_, err = h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, int32(2), requestCount.Load())
	})

	t.Run("respects cache size", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"X-Test": []string{"value"}},
				Body:       io.NopCloser(strings.NewReader(fmt.Sprintf("response %d", requestCount.Add(1)))),
			}, nil
		}}

		h := Cache(CacheSize(2))(rmock)

		// first request - should be cached
		req1, _ := http.NewRequest(http.MethodGet, "http://example.com/1", http.NoBody)
		_, _ = h.RoundTrip(req1) // first call: should hit the backend
		_, _ = h.RoundTrip(req1) // second call: should be served from cache

		// second request - should be cached
		req2, _ := http.NewRequest(http.MethodGet, "http://example.com/2", http.NoBody)
		_, _ = h.RoundTrip(req2) // first call: should hit the backend
		_, _ = h.RoundTrip(req2) // second call: should be served from cache

		// third request - triggers eviction of first request
		req3, _ := http.NewRequest(http.MethodGet, "http://example.com/3", http.NoBody)
		_, _ = h.RoundTrip(req3)

		// first request should be evicted, making a new backend call
		_, _ = h.RoundTrip(req1)

		assert.Equal(t, int32(4), requestCount.Load(), "First request should be evicted and re-fetched")
	})

	t.Run("respects allowed methods", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"X-Test": []string{"value"}},
				Body:       io.NopCloser(strings.NewReader("response body")),
			}, nil
		}}

		h := Cache(CacheMethods(http.MethodGet, http.MethodPost))(rmock)

		// GET request should be cached
		req1, _ := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		_, err := h.RoundTrip(req1)
		require.NoError(t, err)
		_, err = h.RoundTrip(req1)
		require.NoError(t, err)
		assert.Equal(t, int32(1), requestCount.Load(), "GET requests should be cached")

		// POST request should be cached
		req2, _ := http.NewRequest(http.MethodPost, "http://example.com/", http.NoBody)
		_, err = h.RoundTrip(req2)
		require.NoError(t, err)
		_, err = h.RoundTrip(req2)
		require.NoError(t, err)
		assert.Equal(t, int32(2), requestCount.Load(), "POST requests should use different cache key")

		// PUT request should not be cached
		req3, _ := http.NewRequest(http.MethodPut, "http://example.com/", http.NoBody)
		_, err = h.RoundTrip(req3)
		require.NoError(t, err)
		_, err = h.RoundTrip(req3)
		require.NoError(t, err)
		assert.Equal(t, int32(4), requestCount.Load(), "PUT requests should not be cached")
	})
}

func TestCache_Keys(t *testing.T) {
	t.Run("different URLs get different cache entries", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(r.URL.Path)),
			}, nil
		}}

		h := Cache()(rmock)

		req1, err := http.NewRequest(http.MethodGet, "http://example.com/1", http.NoBody)
		require.NoError(t, err)
		resp1, err := h.RoundTrip(req1)
		require.NoError(t, err)
		body1, err := io.ReadAll(resp1.Body)
		require.NoError(t, err)
		err = resp1.Body.Close()
		require.NoError(t, err)

		req2, err := http.NewRequest(http.MethodGet, "http://example.com/2", http.NoBody)
		require.NoError(t, err)
		resp2, err := h.RoundTrip(req2)
		require.NoError(t, err)
		body2, err := io.ReadAll(resp2.Body)
		require.NoError(t, err)
		err = resp2.Body.Close()
		require.NoError(t, err)

		assert.Equal(t, "/1", string(body1))
		assert.Equal(t, "/2", string(body2))
		assert.Equal(t, int32(2), requestCount.Load())
	})

	t.Run("different Host with the same URL gets different cache entries", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(r.Host)),
			}, nil
		}}

		h := Cache()(rmock)

		get := func(t *testing.T, host string) string {
			t.Helper()
			req, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
			require.NoError(t, err)
			req.Host = host
			resp, err := h.RoundTrip(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			return string(body)
		}

		assert.Equal(t, "victim.example", get(t, "victim.example"))
		assert.Equal(t, "attacker.example", get(t, "attacker.example"))
		assert.Equal(t, int32(2), requestCount.Load())

		// repeated request with the same Host is served from cache
		assert.Equal(t, "victim.example", get(t, "victim.example"))
		assert.Equal(t, int32(2), requestCount.Load())
	})

	t.Run("Host matching the URL host shares the cache entry", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("body"))}, nil
		}}

		h := Cache()(rmock)

		req1, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		resp1, err := h.RoundTrip(req1)
		require.NoError(t, err)
		require.NoError(t, resp1.Body.Close())

		req2, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		req2.Host = "example.com"
		resp2, err := h.RoundTrip(req2)
		require.NoError(t, err)
		require.NoError(t, resp2.Body.Close())

		assert.Equal(t, int32(1), requestCount.Load())
	})

	t.Run("empty Host falls back to the URL host", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(_ *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("body"))}, nil
		}}

		h := Cache()(rmock)

		req1, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		req1.Host = "" // http.NewRequest fills Host from the URL, clear it to get the fallback
		resp1, err := h.RoundTrip(req1)
		require.NoError(t, err)
		require.NoError(t, resp1.Body.Close())

		req2, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		require.Equal(t, "example.com", req2.Host)
		resp2, err := h.RoundTrip(req2)
		require.NoError(t, err)
		require.NoError(t, resp2.Body.Close())

		assert.Equal(t, int32(1), requestCount.Load())
	})

	t.Run("header value can not impersonate another header", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(_ *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("body"))}, nil
		}}

		h := Cache(CacheWithHeaders("X-A", "X-B"))(rmock)

		// a crafted header value must not produce the key of the two separate headers below
		req1, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		req1.Header.Set("X-A", "1||X-B:2")
		resp1, err := h.RoundTrip(req1)
		require.NoError(t, err)
		require.NoError(t, resp1.Body.Close())

		req2, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		req2.Header.Set("X-A", "1")
		req2.Header.Set("X-B", "2")
		resp2, err := h.RoundTrip(req2)
		require.NoError(t, err)
		require.NoError(t, resp2.Body.Close())

		// a multi-valued header must not produce the key of the two separate headers either
		req3, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		req3.Header.Add("X-A", "1")
		req3.Header.Add("X-A", "X-B")
		req3.Header.Add("X-A", "2")
		resp3, err := h.RoundTrip(req3)
		require.NoError(t, err)
		require.NoError(t, resp3.Body.Close())

		assert.Equal(t, int32(3), requestCount.Load())
	})

	t.Run("includes headers in cache key when configured", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(r.Header.Get("X-Test"))),
			}, nil
		}}

		h := Cache(CacheWithHeaders("X-Test"))(rmock)
		req1, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		req1.Header.Set("X-Test", "value1")
		resp1, err := h.RoundTrip(req1)
		require.NoError(t, err)
		body1, err := io.ReadAll(resp1.Body)
		require.NoError(t, err)
		err = resp1.Body.Close()
		require.NoError(t, err)

		req2, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
		require.NoError(t, err)
		req2.Header.Set("X-Test", "value2")
		resp2, err := h.RoundTrip(req2)
		require.NoError(t, err)
		body2, err := io.ReadAll(resp2.Body)
		require.NoError(t, err)
		err = resp2.Body.Close()
		require.NoError(t, err)

		assert.Equal(t, "value1", string(body1))
		assert.Equal(t, "value2", string(body2))
		assert.Equal(t, int32(2), requestCount.Load())
	})

	t.Run("matches selected headers in any case", func(t *testing.T) {
		calls := 0
		h := Cache(CacheWithHeaders("Authorization"))(&mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		}})
		for _, header := range []http.Header{{"authorization": {"1"}}, {"authorization": {"2"}}, {"Authorization": {"3"}}, {}} {
			req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
			require.NoError(t, err)
			req.Header = header
			for range 2 {
				resp, err := h.RoundTrip(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
			}
		}
		assert.Equal(t, 4, calls)
	})

	t.Run("opaque URLs of different requests get different cache entries", func(t *testing.T) {
		calls := 0
		h := Cache()(&mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
		}})
		for _, tt := range []struct{ addr, opaque string }{
			{"http://one.example.com/path", ""},
			{"http://one.example.com/path", "//one.example.com/path"},
			{"http://one.example.com/path", "/a%2Fb"},
			{"http://two.example.com/path", "/a%2Fb"},
			{"http://alice:1@one.example.com/path", "/a%2Fb"},
			{"http://bob:2@one.example.com/path", "/a%2Fb"},
		} {
			req, err := http.NewRequest("GET", tt.addr, http.NoBody)
			require.NoError(t, err)
			req.Host, req.URL.Opaque = "example.com", tt.opaque
			before := calls
			for range 2 {
				resp, err := h.RoundTrip(req)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
			}
			assert.Equal(t, before+1, calls, "%s, opaque %q", tt.addr, tt.opaque)
		}
	})

	t.Run("includes body in cache key when configured", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}}

		h := Cache(CacheWithBody)(rmock)
		req1, err := http.NewRequest(http.MethodGet, "http://example.com/", strings.NewReader("body1"))
		require.NoError(t, err)
		resp1, err := h.RoundTrip(req1)
		require.NoError(t, err)
		body1, err := io.ReadAll(resp1.Body)
		require.NoError(t, err)
		err = resp1.Body.Close()
		require.NoError(t, err)

		req2, err := http.NewRequest(http.MethodGet, "http://example.com/", strings.NewReader("body2"))
		require.NoError(t, err)
		resp2, err := h.RoundTrip(req2)
		require.NoError(t, err)
		body2, err := io.ReadAll(resp2.Body)
		require.NoError(t, err)
		err = resp2.Body.Close()
		require.NoError(t, err)

		assert.Equal(t, "body1", string(body1))
		assert.Equal(t, "body2", string(body2))
		assert.Equal(t, int32(2), requestCount.Load())
	})
}

func TestCache_EdgeCases(t *testing.T) {

	t.Run("expired cache entry should be ignored", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader("fresh response")),
			}, nil
		}}

		h := Cache(CacheTTL(50 * time.Millisecond))(rmock)

		req, err := http.NewRequest(http.MethodGet, "http://example.com/expired", http.NoBody)
		require.NoError(t, err, "failed to create request")

		_, err = h.RoundTrip(req)
		require.NoError(t, err, "first request should not fail")
		assert.Equal(t, int32(1), requestCount.Load(), "first request should hit backend")

		time.Sleep(100 * time.Millisecond)

		_, err = h.RoundTrip(req)
		require.NoError(t, err, "second request should not fail")
		assert.Equal(t, int32(2), requestCount.Load(), "expired cache entry should not be used")
	})

	t.Run("cache size 1 should evict immediately", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader("cached response")),
			}, nil
		}}

		h := Cache(CacheSize(1))(rmock)

		req1, err := http.NewRequest(http.MethodGet, "http://example.com/1", http.NoBody)
		require.NoError(t, err, "failed to create request 1")
		req2, err := http.NewRequest(http.MethodGet, "http://example.com/2", http.NoBody)
		require.NoError(t, err, "failed to create request 2")
		req3, err := http.NewRequest(http.MethodGet, "http://example.com/3", http.NoBody)
		require.NoError(t, err, "failed to create request 3")

		_, err = h.RoundTrip(req1)
		require.NoError(t, err)

		_, err = h.RoundTrip(req2)
		require.NoError(t, err)

		_, err = h.RoundTrip(req3)
		require.NoError(t, err)

		_, err = h.RoundTrip(req1)
		require.NoError(t, err)

		assert.Equal(t, int32(4), requestCount.Load(), "each request should evict the previous one")
	})

	t.Run("closes response failed to read", func(t *testing.T) {
		body := &closeRecorder{Reader: iotest.ErrReader(io.ErrUnexpectedEOF)}
		rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: body}, nil
		}}
		req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
		require.NoError(t, err)

		_, err = Cache()(rmock).RoundTrip(req)
		require.EqualError(t, err, "cache: failed to read response body: unexpected EOF")
		assert.True(t, body.closed.Load())
	})

	t.Run("response with nil body is not cached", func(t *testing.T) {
		calls := 0
		rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: 200, ContentLength: 4}, nil
		}}
		h := Cache()(rmock)
		for range 2 {
			req, err := http.NewRequest("GET", "http://example.com/", http.NoBody)
			require.NoError(t, err)
			resp, err := h.RoundTrip(req)
			require.NoError(t, err)
			assert.Nil(t, resp.Body)
			assert.EqualValues(t, 4, resp.ContentLength)
		}
		assert.Equal(t, 2, calls)
	})

	t.Run("only specified status codes should be cached", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 202, // not in allowed list
				Body:       io.NopCloser(strings.NewReader("not cached")),
			}, nil
		}}

		h := Cache(CacheStatuses(200, 201, 204))(rmock)

		req, err := http.NewRequest(http.MethodGet, "http://example.com/status", http.NoBody)
		require.NoError(t, err, "failed to create request")

		_, err = h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, int32(1), requestCount.Load(), "first request should hit backend")

		_, err = h.RoundTrip(req)
		require.NoError(t, err)
		assert.Equal(t, int32(2), requestCount.Load(), "non-allowed status codes should not be cached")
	})

	t.Run("headers should be included in cache key when configured", func(t *testing.T) {
		var requestCount atomic.Int32
		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			requestCount.Add(1)
			return &http.Response{
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(r.Header.Get("Authorization"))),
			}, nil
		}}

		h := Cache(CacheWithHeaders("Authorization"))(rmock)

		req1, err := http.NewRequest(http.MethodGet, "http://example.com/auth", http.NoBody)
		require.NoError(t, err, "failed to create request 1")
		req1.Header.Set("Authorization", "Bearer token1")

		resp1, err := h.RoundTrip(req1)
		require.NoError(t, err)
		body1, err := io.ReadAll(resp1.Body)
		require.NoError(t, err)
		err = resp1.Body.Close()
		require.NoError(t, err)

		resp2, err := h.RoundTrip(req1) // second call should hit cache
		require.NoError(t, err)
		body2, err := io.ReadAll(resp2.Body)
		require.NoError(t, err)
		err = resp2.Body.Close()
		require.NoError(t, err)

		req2, err := http.NewRequest(http.MethodGet, "http://example.com/auth", http.NoBody)
		require.NoError(t, err, "failed to create request 2")
		req2.Header.Set("Authorization", "Bearer token2")

		resp3, err := h.RoundTrip(req2)
		require.NoError(t, err)
		body3, err := io.ReadAll(resp3.Body)
		require.NoError(t, err)
		err = resp3.Body.Close()
		require.NoError(t, err)

		assert.Equal(t, "Bearer token1", string(body1), "first request should be cached separately")
		assert.Equal(t, "Bearer token1", string(body2), "second request should be served from cache")
		assert.Equal(t, "Bearer token2", string(body3), "third request should be a new cache entry")
		assert.Equal(t, int32(2), requestCount.Load(), "each authorization header should generate a new cache entry")
	})
}

func TestCache_SharedResponses(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/login" {
			w.Header().Set("Set-Cookie", "session=1")
		}
		w.Header()["Cache-Control"] = r.URL.Query()["cc"]
	}))
	defer ts.Close()

	type ctxKey struct{}
	below := func(next http.RoundTripper) http.RoundTripper { // sets a credential for some users only
		return RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if user := req.Context().Value(ctxKey{}).(string); user != "" {
				req.Header.Set("Authorization", user)
			}
			return next.RoundTrip(req)
		})
	}

	type call struct{ user, header, value, path, method, body string }
	post := func(body string) call { return call{method: "POST", body: body} }
	tests := []struct {
		name  string
		below RoundTripperHandler
		opts  []CacheOption
		calls []call
		each  int // requests to the server if every call has a client of its own, as with Do
		one   int // the same with one client for all calls
	}{
		{name: "same request", calls: []call{{}, {}, {}}, each: 1, one: 1},
		{name: "header", calls: []call{{header: "X-Key", value: "1"}, {header: "X-Key", value: "2"}, {header: "X-Key", value: "1"}},
			each: 2, one: 1},
		{name: "header not canonical", calls: []call{{header: "x-key", value: "1"}, {header: "x-key", value: "2"}}, each: 2, one: 1},
		{name: "header not selected", opts: []CacheOption{CacheWithHeaders("Accept")},
			calls: []call{{header: "X-Key", value: "1"}, {header: "X-Key", value: "2"}}, each: 2, one: 1},
		{name: "header selected", opts: []CacheOption{CacheWithHeaders("X-Key")},
			calls: []call{{header: "X-Key", value: "1"}, {header: "X-Key", value: "2"}, {header: "X-Key", value: "2"}}, each: 2, one: 2},
		{name: "middleware below", below: below, calls: []call{{}, {user: "a"}, {}}, each: 3, one: 1},
		{name: "cookie in the response", calls: []call{{path: "/login"}, {path: "/login"}}, each: 2, one: 1},
		{name: "no-store", calls: []call{{path: "/?cc=no-store"}, {path: "/?cc=no-store"}}, each: 2, one: 1},
		{name: "private", calls: []call{{path: "/?cc=private"}, {path: "/?cc=private"}}, each: 2, one: 1},
		{name: "private with a value, in a list", calls: []call{{path: "/?cc=max-age%3D9+,+Private+%3D%22X-Key%22"},
			{path: "/?cc=max-age%3D9+,+Private+%3D%22X-Key%22"}}, each: 2, one: 1},
		{name: "no-store in the second header", calls: []call{{path: "/?cc=max-age%3D9&cc=NO-STORE"},
			{path: "/?cc=max-age%3D9&cc=NO-STORE"}}, each: 2, one: 1},
		{name: "other directives", calls: []call{{path: "/?cc=public,max-age%3D9&cc=x-private"},
			{path: "/?cc=public,max-age%3D9&cc=x-private"}}, each: 1, one: 1},
		{name: "body not in the key", opts: []CacheOption{CacheMethods("POST")}, calls: []call{post("1"), post("2")}, each: 2, one: 1},
		{name: "body in the key", opts: []CacheOption{CacheMethods("POST"), CacheWithBody},
			calls: []call{post("1"), post("2"), post("1"), post("")}, each: 3, one: 3},
		{name: "size 0", opts: []CacheOption{CacheSize(0)}, calls: []call{{}, {}}, each: 2, one: 2},
	}
	run := func(t *testing.T, requests []call, client func() http.RoundTripper) int {
		t.Helper()
		calls.Store(0)
		for _, c := range requests {
			body := io.Reader(http.NoBody)
			if c.body != "" {
				body = strings.NewReader(c.body)
			}
			req, err := http.NewRequestWithContext(context.WithValue(context.Background(), ctxKey{}, c.user), c.method, ts.URL+c.path, body)
			require.NoError(t, err)
			if c.header != "" {
				req.Header[c.header] = []string{c.value}
			}
			resp, err := client().RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
		}
		return int(calls.Load())
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chain := func(h RoundTripperHandler) func() http.RoundTripper {
				transport := &http.Transport{}
				t.Cleanup(transport.CloseIdleConnections)
				return func() http.RoundTripper {
					if tt.below != nil {
						return h(tt.below(transport))
					}
					return h(transport)
				}
			}
			h := Cache(tt.opts...)
			assert.Equal(t, tt.each, run(t, tt.calls, chain(h)), "a client for each call")
			assert.Equal(t, tt.each, run(t, tt.calls, chain(h)), "another transport")
			client := chain(Cache(tt.opts...))()
			assert.Equal(t, tt.one, run(t, tt.calls, func() http.RoundTripper { return client }), "one client")
		})
	}

	t.Run("opaque URL", func(t *testing.T) {
		other := httptest.NewServer(ts.Config.Handler)
		defer other.Close()
		h := Cache()
		calls.Store(0)
		for _, addr := range []string{ts.URL, other.URL, ts.URL} {
			req, err := http.NewRequest("GET", addr, http.NoBody)
			require.NoError(t, err)
			req.Host, req.URL.Opaque = "example.com", "/a%2Fb"
			resp, err := h(http.DefaultTransport).RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
		}
		assert.EqualValues(t, 2, calls.Load(), "one for each server")
	})

	t.Run("body that is not complete", func(t *testing.T) {
		newRequest := func(body string, length int64) *http.Request {
			req, err := http.NewRequest("POST", ts.URL, io.NopCloser(strings.NewReader(body)))
			require.NoError(t, err)
			req.ContentLength = length
			return req
		}
		h := Cache(CacheMethods("POST"), CacheWithBody)
		for _, tt := range []struct {
			name, body string
			length     int64
			calls      int
		}{
			{"already read", "", 4, 2},
			{"already read in part", "dy", 4, 2},
			{"already read, unknown length", "", -1, 1},
		} {
			next := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: http.NoBody}, r.Body.Close()
			}}
			client := h(next)
			for range 2 {
				resp, err := client.RoundTrip(newRequest(tt.body, tt.length))
				require.NoError(t, err, tt.name)
				require.NoError(t, resp.Body.Close())
			}
			assert.Equal(t, tt.calls, next.Calls(), tt.name)
		}

		assert.Equal(t, 1, run(t, []call{post("")}, func() http.RoundTripper { return h(http.DefaultTransport) }))
		resp, err := h(http.DefaultTransport).RoundTrip(newRequest("", -1))
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.EqualValues(t, 2, calls.Load(), "the response to the request without a body is not used")
	})
}

func TestCache_WholeResponse(t *testing.T) {
	newResponse := func() *http.Response {
		return &http.Response{Status: "200 Fine", StatusCode: 200, Proto: "HTTP/2.0", ProtoMajor: 2, ContentLength: 4096,
			Header: http.Header{"X-Key": {"1"}}, Trailer: http.Header{"X-Sum": {"2"}}, TransferEncoding: []string{"chunked"},
			TLS: &tls.ConnectionState{ServerName: "example.com"}}
	}
	for method, length := range map[string]int64{"GET": 5, "HEAD": 4096} {
		t.Run(method, func(t *testing.T) {
			calls := 0
			client := Cache(CacheMethods("GET", "HEAD"))(&mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
				calls++
				resp := newResponse()
				resp.Trailer.Del("X-Sum")
				resp.Body, resp.Request = io.NopCloser(trailerReader{strings.NewReader("hello"), resp.Trailer}), r
				return resp, nil
			}})
			for i := range 3 {
				req, err := http.NewRequest(method, "http://example.com/", http.NoBody)
				require.NoError(t, err)
				resp, err := client.RoundTrip(req)
				require.NoError(t, err)
				want := newResponse()
				want.Body, want.Request = resp.Body, req
				if i > 0 {
					want.ContentLength = length
				}
				assert.Equal(t, want, resp)
				assert.Same(t, req, resp.Request)
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, "hello", string(body))

				// the next response is not changed with this one
				resp.Header.Set("X-Key", "changed")
				resp.Trailer.Set("X-Sum", "changed")
				resp.TransferEncoding[0], resp.TLS.ServerName = "changed", "changed"
			}
			assert.Equal(t, 1, calls)
		})
	}
}

// trailerReader sets the trailer at the end of the body, as net/http does
type trailerReader struct {
	io.Reader
	trailer http.Header
}

func (r trailerReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	if err == io.EOF {
		r.trailer.Set("X-Sum", "2")
	}
	return n, err //nolint:wrapcheck // io.EOF has to stay as it is
}

func TestCache_ClosesRequestBody(t *testing.T) {
	for _, opts := range [][]CacheOption{{CacheMethods("POST")}, {CacheMethods("POST"), CacheWithBody}} {
		h := Cache(opts...)(&mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: http.NoBody}, r.Body.Close()
		}})
		for _, name := range []string{"sent", "from the cache"} {
			body := &closeRecorder{Reader: strings.NewReader("body")}
			req, err := http.NewRequest("POST", "http://example.com/", body)
			require.NoError(t, err)
			resp, err := h.RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.True(t, body.closed.Load(), "%s, %d options", name, len(opts))
		}
	}
}

func TestCache_BodyReadError(t *testing.T) {
	calls := 0
	h := Cache(CacheMethods("POST"), CacheWithBody)(&mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}})
	req, err := http.NewRequest("POST", "http://example.com/", http.NoBody)
	require.NoError(t, err)
	resp, err := h.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	errRead := errors.New("oh my")
	body := &closeRecorder{Reader: io.MultiReader(strings.NewReader("bo"), iotest.ErrReader(errRead))}
	req, err = http.NewRequest("POST", "http://example.com/", body)
	require.NoError(t, err)
	resp, err = h.RoundTrip(req) //nolint:bodyclose // there is no response
	require.ErrorIs(t, err, errRead)
	require.EqualError(t, err, "cache: failed to read request body: oh my")
	assert.Nil(t, resp, "not the stored response to the request without a body")
	assert.True(t, body.closed.Load())
	assert.Equal(t, 1, calls)
}

func TestCache_CanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	body := &closeRecorder{Reader: iotest.ErrReader(errors.New("body was read"))}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://example.com/", body)
	require.NoError(t, err)

	_, err = Cache(CacheMethods("POST"), CacheWithBody)(http.DefaultTransport).RoundTrip(req)
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, body.closed.Load())
}

func TestCache_BodyAlreadyRead(t *testing.T) {
	newRequest := func(body string, read int) *http.Request {
		req, err := http.NewRequest("POST", "http://example.com/", strings.NewReader(body))
		require.NoError(t, err)
		_, err = io.CopyN(io.Discard, req.Body, int64(read))
		require.NoError(t, err)
		return req
	}
	a, b := newRequest("A", 0), newRequest("B", 0)
	tests := []struct {
		name     string
		requests []*http.Request
		want     []string
	}{
		{"after an empty one", []*http.Request{newRequest("", 0), newRequest("A", 1)}, []string{"", "A"}},
		{"before an empty one", []*http.Request{newRequest("A", 1), newRequest("", 0)}, []string{"A", ""}},
		{"in part, after the same rest", []*http.Request{newRequest("B", 0), newRequest("AB", 1)}, []string{"B", "AB"}},
		{"in part, before the same rest", []*http.Request{newRequest("AB", 1), newRequest("B", 0)}, []string{"AB", "B"}},
		{"sent again", []*http.Request{a, b, a, b}, []string{"A", "B", "A", "B"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			client := Cache(CacheMethods("POST"), CacheWithBody)(&mocks.RoundTripper{
				RoundTripFunc: func(req *http.Request) (*http.Response, error) {
					calls++
					_, err := io.Copy(io.Discard, req.Body)
					require.NoError(t, err)
					body, err := req.GetBody() // http.Transport can send it in place of a body that was read
					require.NoError(t, err)
					return &http.Response{StatusCode: 200, Body: body}, nil
				}})
			for i, req := range tt.requests {
				resp, err := client.RoundTrip(req)
				require.NoError(t, err)
				body, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, tt.want[i], string(body), "request %d", i)
			}
			assert.Equal(t, len(tt.requests), calls)
		})
	}
}

func TestCache_BodyRestoredByRetry(t *testing.T) {
	calls := 0
	h := Cache(CacheMethods("POST"), CacheWithBody)(Retry(2, 0, RetryBufferBodies(true))(&mocks.RoundTripper{
		RoundTripFunc: func(req *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			if calls == 2 {
				return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
		}}))
	req, err := http.NewRequest("POST", "http://example.com/", io.NopCloser(strings.NewReader("A")))
	require.NoError(t, err)
	empty, err := http.NewRequest("POST", "http://example.com/", http.NoBody)
	require.NoError(t, err)
	for i, tt := range []struct {
		req  *http.Request
		want string
	}{{req, "A"}, {req, "A"}, {empty, ""}} {
		resp, err := h.RoundTrip(tt.req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, tt.want, string(body), "request %d", i)
	}
	assert.Equal(t, 4, calls)
}

func TestCache_EmptyBody(t *testing.T) {
	var sent io.ReadCloser
	h := Cache(CacheMethods("POST"), CacheWithBody)(&mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
		sent = r.Body
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}})
	req, err := http.NewRequest("POST", "http://example.com/", http.NoBody)
	require.NoError(t, err)
	resp, err := h.RoundTrip(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.NoBody, sent, "another body makes the transport send a chunked request")
}

func TestCache_EmptyBodyOfUnknownLength(t *testing.T) {
	calls := 0
	h := Cache(CacheWithBody)(&mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	}})
	for i := 0; i < 2; i++ {
		// the body of an incoming HTTP/2 request without one looks like this to the client that passes it on
		req, err := http.NewRequest("GET", "http://example.com/", io.NopCloser(strings.NewReader("")))
		require.NoError(t, err)
		resp, err := h.RoundTrip(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}
	assert.Equal(t, 1, calls)
}

func TestCacheStore(t *testing.T) {
	s := newCacheStore()
	a, b, c := cacheKey{hash: "a"}, cacheKey{hash: "b"}, cacheKey{hash: "c"}
	for _, key := range []cacheKey{a, b, a} { // the second "a" is a request that ran at the same time as the first one
		s.put(key, CacheEntry{}, 2)
	}
	assert.Equal(t, []cacheKey{b, a}, s.keys)
	s.put(c, CacheEntry{}, 2)
	assert.Equal(t, []cacheKey{a, c}, s.keys)
	assert.Len(t, s.entries, 2)

	_, found := s.get(a, time.Hour)
	assert.True(t, found)
	_, found = s.get(a, 0)
	assert.False(t, found, "expired")
	assert.Empty(t, s.keys)
	assert.Empty(t, s.entries)
}
