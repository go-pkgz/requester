package middleware

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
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

	t.Run("stress test", func(t *testing.T) {
		if testing.Short() {
			t.Skip("skipping stress test in short mode")
		}

		var (
			active    atomic.Int32
			maxActive atomic.Int32
			errs      atomic.Int32
		)

		rmock := &mocks.RoundTripper{RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			defer active.Add(-1)
			for {
				current := active.Load()
				stored := maxActive.Load()
				if current > stored {
					maxActive.CompareAndSwap(stored, current)
				}
				if current <= stored {
					break
				}
			}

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

		assert.LessOrEqual(t, maxActive.Load(), int32(5), "should never exceed max concurrent")
		t.Logf("errors encountered: %d", errs.Load())
	})
}
