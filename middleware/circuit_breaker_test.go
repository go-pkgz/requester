package middleware

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/requester/middleware/mocks"
)

func TestCircuitBreaker(t *testing.T) {

	cbMock := &mocks.CircuitBreakerSvcMock{
		ExecuteFunc: func(req func() (any, error)) (any, error) {
			return req()
		},
	}

	rmock := &mocks.RoundTripper{
		RoundTripFunc: func(r *http.Request) (*http.Response, error) {
			resp := &http.Response{StatusCode: 201}
			return resp, nil
		},
	}

	req, err := http.NewRequest("GET", "http://example.com/blah", http.NoBody)
	require.NoError(t, err)

	h := CircuitBreaker(cbMock)

	resp, err := h(rmock).RoundTrip(req)
	require.NoError(t, err)
	assert.Equal(t, 201, resp.StatusCode)

	assert.Equal(t, 1, rmock.Calls())
	assert.Len(t, cbMock.ExecuteCalls(), 1)
}

func TestCircuitBreaker_ClosesUnsentBody(t *testing.T) {
	cbMock := &mocks.CircuitBreakerSvcMock{ExecuteFunc: func(func() (any, error)) (any, error) {
		return nil, errors.New("circuit is open")
	}}
	rmock := &mocks.RoundTripper{RoundTripFunc: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200}, nil
	}}
	body := &closeRecorder{Reader: strings.NewReader("test body")}
	req, err := http.NewRequest("POST", "http://example.com/blah", body)
	require.NoError(t, err)

	_, err = CircuitBreaker(cbMock)(rmock).RoundTrip(req)
	require.EqualError(t, err, "circuit breaker: circuit is open")
	assert.Equal(t, 0, rmock.Calls())
	assert.True(t, body.closed.Load())
}
