package logger

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/requester/middleware"
	"github.com/go-pkgz/requester/middleware/mocks"
)

func TestMiddleware_Handle(t *testing.T) {
	outBuf := bytes.NewBuffer(nil)
	loggerMock := &mocks.LoggerSvc{
		LogfFunc: func(format string, args ...any) {
			_, _ = fmt.Fprintf(outBuf, format, args...)
		},
	}
	l := New(loggerMock)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("k1", "v1")
		_, err := w.Write([]byte("something"))
		assert.NoError(t, err)
	}))

	client := http.Client{Transport: l.Middleware(http.DefaultTransport)}
	req, err := http.NewRequest("GET", ts.URL+"?k=v", http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)

	t.Log(outBuf.String())
	assert.True(t, strings.HasPrefix(outBuf.String(), "GET http://127.0.0.1:"))
	assert.Contains(t, outBuf.String(), "time:")

	assert.Len(t, loggerMock.LogfCalls(), 1)
}

func TestMiddleware_HandleWithOptions(t *testing.T) {
	outBuf := bytes.NewBuffer(nil)
	loggerMock := &mocks.LoggerSvc{
		LogfFunc: func(format string, args ...any) {
			_, _ = fmt.Fprintf(outBuf, format, args...)
		},
	}
	l := New(loggerMock, WithBody, WithHeaders, Prefix("HIT"))

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("k1", "v1")
		_, err := w.Write([]byte("something"))
		assert.NoError(t, err)
	}))

	client := http.Client{Transport: l.Middleware(http.DefaultTransport)}
	req, err := http.NewRequest("POST", ts.URL+"?k=v", bytes.NewBufferString("blah1 blah2\nblah3"))
	require.NoError(t, err)
	req.Header.Set("inkey", "inval")

	resp, err := client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)

	t.Log(outBuf.String())
	assert.True(t, strings.HasPrefix(outBuf.String(), "HIT POST http://127.0.0.1:"))
	assert.Contains(t, outBuf.String(), "time:")
	assert.Contains(t, outBuf.String(), `{"Inkey":["inval"]}`)
	assert.Contains(t, outBuf.String(), `body: blah1 blah2 blah3`)

	assert.Len(t, loggerMock.LogfCalls(), 1)
}
func TestLogger_EdgeCases(t *testing.T) {
	t.Run("non-standard headers", func(t *testing.T) {
		outBuf := bytes.NewBuffer(nil)
		loggerMock := &mocks.LoggerSvc{
			LogfFunc: func(format string, args ...any) {
				_, _ = fmt.Fprintf(outBuf, format, args...)
			},
		}
		l := New(loggerMock, WithHeaders)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("k1", "v1")
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer ts.Close()

		req, err := http.NewRequest("GET", ts.URL+"?k=v", http.NoBody)
		require.NoError(t, err)

		// use complex unicode char sequence that might affect json marshaling
		req.Header.Set("Test-Header", "привет世界")
		req.Header.Set("Multiple-Values", "val1")
		req.Header.Add("Multiple-Values", "val2")

		client := http.Client{Transport: l.Middleware(http.DefaultTransport)}
		resp, err := client.Do(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)

		logOutput := outBuf.String()
		assert.Contains(t, logOutput, "Test-Header")
		assert.Contains(t, logOutput, "привет世界")
		assert.Contains(t, logOutput, "Multiple-Values")
		assert.Contains(t, logOutput, "val1")
		assert.Contains(t, logOutput, "val2")
	})

	t.Run("prefix handling", func(t *testing.T) {
		outBuf := bytes.NewBuffer(nil)
		loggerMock := &mocks.LoggerSvc{
			LogfFunc: func(format string, args ...any) {
				_, _ = fmt.Fprintf(outBuf, format, args...)
			},
		}
		l := New(loggerMock, Prefix("TEST-PREFIX"))

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer ts.Close()

		client := http.Client{Transport: l.Middleware(http.DefaultTransport)}
		resp, err := client.Get(ts.URL)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)

		assert.True(t, strings.HasPrefix(outBuf.String(), "TEST-PREFIX"))
	})

	t.Run("large body truncation", func(t *testing.T) {
		outBuf := bytes.NewBuffer(nil)
		loggerMock := &mocks.LoggerSvc{
			LogfFunc: func(format string, args ...any) {
				_, _ = fmt.Fprintf(outBuf, format, args...)
			},
		}
		l := New(loggerMock, WithBody)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer ts.Close()

		largeBody := strings.Repeat("x", 2000)
		req, err := http.NewRequest("POST", ts.URL, strings.NewReader(largeBody))
		require.NoError(t, err)

		client := http.Client{Transport: l.Middleware(http.DefaultTransport)}
		resp, err := client.Do(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)

		output := outBuf.String()
		assert.Contains(t, output, "...")
		assert.Less(t, len(output), len(largeBody))
	})

	t.Run("multiline body", func(t *testing.T) {
		outBuf := bytes.NewBuffer(nil)
		loggerMock := &mocks.LoggerSvc{
			LogfFunc: func(format string, args ...any) {
				_, _ = fmt.Fprintf(outBuf, format, args...)
			},
		}
		l := New(loggerMock, WithBody)

		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer ts.Close()

		bodyContent := "line1\nline2\nline3"
		req, err := http.NewRequest("POST", ts.URL, strings.NewReader(bodyContent))
		require.NoError(t, err)

		client := http.Client{Transport: l.Middleware(http.DefaultTransport)}
		resp, err := client.Do(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)

		output := outBuf.String()
		assert.NotContains(t, output, "\n")
		assert.Contains(t, output, "line1 line2 line3")
	})

	t.Run("nil logger", func(t *testing.T) {
		l := New(nil, WithBody)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := w.Write([]byte("ok"))
			assert.NoError(t, err)
		}))
		defer ts.Close()

		req, err := http.NewRequest("POST", ts.URL, strings.NewReader("test"))
		require.NoError(t, err)

		client := http.Client{Transport: l.Middleware(http.DefaultTransport)}
		resp, err := client.Do(req)
		require.NoError(t, err)
		assert.Equal(t, 200, resp.StatusCode)
	})
}

func TestMiddleware_PercentInTheLine(t *testing.T) {
	next := middleware.RoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})

	tests := []struct {
		name   string
		format func(format string, args ...any) string
	}{
		{name: "always formats, like log.Printf", format: fmt.Sprintf},
		{name: "formats with arguments only, like lgr", format: func(format string, args ...any) string {
			if len(args) == 0 {
				return format
			}
			return fmt.Sprintf(format, args...)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out string
			svc := Func(func(format string, args ...any) { out += tt.format(format, args...) })
			req, err := http.NewRequest(http.MethodPost, "http://example.com/a%20b?q=c%2Fd", strings.NewReader("100% sure, %d items"))
			require.NoError(t, err)
			req.Header.Set("X-Test", "50%s")
			resp, err := New(svc, WithBody, WithHeaders).Middleware(next).RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())

			assert.Contains(t, out, "POST http://example.com/a%20b?q=c%2Fd, ")
			assert.Contains(t, out, `{"X-Test":["50%s"]}`)
			assert.Contains(t, out, "body: 100% sure, %d items")
		})
	}
}

func TestMiddleware_NoBody(t *testing.T) {
	twice := &mocks.RepeaterSvcMock{DoFunc: func(_ context.Context, fun func() error, _ ...error) error {
		if fun() == nil {
			return nil
		}
		return fun()
	}}
	for name, h := range map[string]middleware.RoundTripperHandler{
		"retry": middleware.Retry(2, time.Millisecond), "repeater": middleware.Repeater(twice)} {
		t.Run(name, func(t *testing.T) {
			rmock := &mocks.RoundTripper{}
			rmock.RoundTripFunc = func(*http.Request) (*http.Response, error) {
				if rmock.Calls() == 1 {
					return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
				}
				return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
			}
			var line string
			loggerMock := &mocks.LoggerSvc{LogfFunc: func(format string, args ...any) { line = fmt.Sprintf(format, args...) }}
			req, err := http.NewRequest("GET", "http://example.com/blah", http.NoBody)
			require.NoError(t, err)
			resp, err := New(loggerMock, WithBody).Middleware(h(rmock)).RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, 200, resp.StatusCode)
			assert.Equal(t, 2, rmock.Calls())
			assert.Contains(t, line, "GET http://example.com/blah,  body: , time: ")
		})
	}
}

func TestMiddleware_BodyReadError(t *testing.T) {
	t.Run("the request fails", func(t *testing.T) {
		ts := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
		}))
		defer ts.Close()

		req, err := http.NewRequest("POST", ts.URL, &brokenBody{data: "abc"})
		require.NoError(t, err)
		client := http.Client{Transport: New(Func(t.Logf), WithBody).Middleware(http.DefaultTransport)}
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})

	t.Run("the next round tripper gets the same body", func(t *testing.T) {
		body := &brokenBody{data: "abc"}
		next := middleware.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
			data, err := io.ReadAll(req.Body)
			assert.Equal(t, "abc", string(data))
			assert.False(t, body.closed)
			require.NoError(t, req.Body.Close())
			assert.True(t, body.closed)
			return nil, fmt.Errorf("read body: %w", err)
		})

		req, err := http.NewRequest("POST", "http://example.com", body)
		require.NoError(t, err)
		_, err = New(Func(t.Logf), WithBody).Middleware(next).RoundTrip(req)
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	})
}

func TestMiddleware_CanceledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	body := &brokenBody{data: "abc"}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://example.com", body)
	require.NoError(t, err)

	_, err = New(Func(t.Logf), WithBody).Middleware(http.DefaultTransport).RoundTrip(req)
	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, body.done, "reading the body can block")
	assert.True(t, body.closed)
}

// brokenBody returns the error once and io.EOF after it, like the body of an incoming request when its client disconnects
type brokenBody struct {
	data   string
	done   bool
	closed bool
}

func (b *brokenBody) Read(p []byte) (int, error) {
	if b.done {
		return 0, io.EOF
	}
	b.done = true
	return copy(p, b.data), io.ErrUnexpectedEOF
}

func (b *brokenBody) Close() error {
	b.closed = true
	return nil
}
