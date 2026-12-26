package cache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/go-pkgz/requester/middleware"
	"github.com/go-pkgz/requester/middleware/mocks"
)

func Test_extractCacheKey(t *testing.T) {
	makeReq := func(method, url string, body io.Reader, headers http.Header) *http.Request {
		res, err := http.NewRequest(method, url, body)
		assert.NoError(t, err)
		if headers != nil {
			res.Header = headers
		}
		return res
	}

	withHost := func(r *http.Request, host string) *http.Request {
		r.Host = host
		return r
	}

	tbl := []struct {
		req     *http.Request
		opts    []func(m *Middleware)
		keyDbg  string
		keyHash string
	}{
		{
			req:     makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil, nil),
			opts:    []func(m *Middleware){},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##0:##0:",
			keyHash: "b8850f76501e16a373f5b09ac8114d3aa4e7eb8a8ee661a69afaf31fb8fc5ae9",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil,
				http.Header{"keyDbg": []string{"val1", "val2"}, "k2": []string{"v22"}}),
			opts:    []func(m *Middleware){KeyWithHeaders},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##34:20:6:keyDbg4:val14:val29:2:k23:v22##0:",
			keyHash: "43cd56baf61e3473a41f14a8da6ec38bd756c4113b9488e7ce30ec2d6e1c7d9f",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil,
				http.Header{"keyDbg": []string{"val1", "val2"}, "k2": []string{"v22"}}),
			opts:    []func(m *Middleware){KeyWithHeadersIncluded("k2")},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##11:9:2:k23:v22##0:",
			keyHash: "e2232d5e2d796f7a4e08b6147f81b1052c49cbf6ef2aacb1f4c2373393ad6a86",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil,
				http.Header{"keyDbg": []string{"val1", "val2"}, "k2": []string{"v22"}}),
			opts:    []func(m *Middleware){KeyWithHeadersExcluded("k2")},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##23:20:6:keyDbg4:val14:val2##0:",
			keyHash: "6405827711ad3b35a9be9127b96b46a424180f64c1f1268d86929ad5939c3533",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil,
				http.Header{"keyDbg": []string{"val1", "val2"}, "k2": []string{"v22"}}),
			opts:    []func(m *Middleware){KeyWithHeadersExcluded("xyz", "abc")},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##34:20:6:keyDbg4:val14:val29:2:k23:v22##0:",
			keyHash: "43cd56baf61e3473a41f14a8da6ec38bd756c4113b9488e7ce30ec2d6e1c7d9f",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", bytes.NewBufferString("something"),
				http.Header{"keyDbg": []string{"val1", "val2"}, "k2": []string{"v22"}}),
			opts:    []func(m *Middleware){KeyWithHeadersExcluded("xyz", "abc")},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##34:20:6:keyDbg4:val14:val29:2:k23:v22##0:",
			keyHash: "43cd56baf61e3473a41f14a8da6ec38bd756c4113b9488e7ce30ec2d6e1c7d9f",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", bytes.NewBufferString("something"),
				http.Header{"keyDbg": []string{"val1", "val2"}, "k2": []string{"v22"}}),
			opts:    []func(m *Middleware){KeyWithHeadersExcluded("xyz", "abc"), KeyWithBody},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##34:20:6:keyDbg4:val14:val29:2:k23:v22##9:something",
			keyHash: "680b407586552fb94994bb00ed5915181f7473f39243aab8828f85deacb7ec15",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil, nil),
			opts: []func(m *Middleware){KeyFunc(func(r *http.Request) string {
				return r.Host
			})},
			keyDbg:  "example.com",
			keyHash: "a379a6f6eeafb9a55e378c118034e2751e682fab9f2d30ab13d2125586ce1947",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil, nil),
			opts: []func(m *Middleware){KeyFunc(func(r *http.Request) string {
				return r.URL.Path
			})},
			keyDbg:  "/1/2",
			keyHash: "c385023fa5c9b3d71679c9557649b476784a44c2f1f71b6d46a5a65694f688a0",
		},
		{ // empty Host falls back to the URL host
			req:     withHost(makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil, nil), ""),
			opts:    []func(m *Middleware){},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##0:##0:",
			keyHash: "b8850f76501e16a373f5b09ac8114d3aa4e7eb8a8ee661a69afaf31fb8fc5ae9",
		},
		{ // a crafted header value must not produce the key of the two separate headers below
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil,
				http.Header{"k1": []string{"v1$$k2:v2"}}),
			opts:    []func(m *Middleware){KeyWithHeaders},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##18:15:2:k19:v1$$k2:v2##0:",
			keyHash: "060b3132211c60c51582a695c02248f35cdaec780c9c1c2099c752b620285410",
		},
		{
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil,
				http.Header{"k1": []string{"v1"}, "k2": []string{"v2"}}),
			opts:    []func(m *Middleware){KeyWithHeaders},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##20:8:2:k12:v18:2:k22:v2##0:",
			keyHash: "997315632a3bdb27d0c0fb3b4741811c372c71e6a043d095cf3faaac6e1f9042",
		},
		{ // a multi-valued header must not produce the key of the two separate headers above
			req: makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil,
				http.Header{"k1": []string{"v1", "k2", "v2"}}),
			opts:    []func(m *Middleware){KeyWithHeaders},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##19:16:2:k12:v12:k22:v2##0:",
			keyHash: "fa0c796430e540656c074c9163e0d66738a16c116fd4542d41eab2d19a185851",
		},
		{ // Host override makes the key differ from the same URL requested without it
			req:     withHost(makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil, nil), "other.example.com"),
			opts:    []func(m *Middleware){},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##17:other.example.com##3:GET##0:##0:",
			keyHash: "e75b27274cf89580f7428e711360f6a0e0bd305f22f80f0c88be1e794f32df67",
		},
		{ // Host repeating the URL host keeps the key of the plain request
			req:     withHost(makeReq("GET", "http://example.com/1/2?k1=v1&k2=v2", nil, nil), "example.com"),
			opts:    []func(m *Middleware){},
			keyDbg:  "34:http://example.com/1/2?k1=v1&k2=v2##11:example.com##3:GET##0:##0:",
			keyHash: "b8850f76501e16a373f5b09ac8114d3aa4e7eb8a8ee661a69afaf31fb8fc5ae9",
		},
	}

	// nolint scopelint
	for i, tt := range tbl {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			c := New(nil, tt.opts...)
			c.dbg = true
			keyDbg, cacheable, err := c.extractCacheKey(tt.req)
			assert.NoError(t, err)
			assert.True(t, cacheable)
			assert.Equal(t, tt.keyDbg, keyDbg)

			c.dbg = false
			keyHash, _, err := c.extractCacheKey(tt.req)
			assert.NoError(t, err)
			assert.Equal(t, tt.keyHash, keyHash)

		})
	}

}

// A persistent cache needs the same keys across upgrades.
func TestMiddleware_PersistentKeys(t *testing.T) {
	tests := []struct {
		name, method string
		headers      http.Header
		body, opaque string
		opts         []func(*Middleware)
		want         string
	}{
		{name: "plain GET", method: "GET",
			want: "4ab1b8866025cb275a48eef0f40aa7fe3b71cf8b019188d036cc0220a03fb05f"},
		{name: "headers", method: "GET", headers: http.Header{"X-Id": {"a", "b"}, "Y": {"c"}, "Z": {"not in the key"}},
			opts: []func(*Middleware){KeyWithHeadersIncluded("x-id", "y"), KeyWithHeadersExcluded("Y")},
			want: "def58d7ada18e9149e22b79f29c9de7610bedabc07890a46bf4042d9a42f097e"},
		{name: "body", method: "POST", body: "hello", opts: []func(*Middleware){Methods("post"), KeyWithBody},
			want: "ebbc7926b023b253f71c96c70d7b1aab60075cfe5a43f86de4af39518062cb11"},
		{name: "opaque URL", method: "GET", opaque: "/a%2Fb",
			want: "76228d616a82a51f49ada0f4389b11421367b5f94102cdd783a5de207eaeecd3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			svc := ServiceFunc(func(key string, _ func() (any, error)) (any, error) {
				got = key
				return []byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"), nil
			})
			req, err := http.NewRequest(tt.method, "http://example.com/data", strings.NewReader(tt.body))
			require.NoError(t, err)
			req.Header, req.URL.Opaque = tt.headers, tt.opaque
			next := middleware.RoundTripperFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("unexpected cache bypass")
			})
			resp, err := New(svc, tt.opts...).Middleware(next).RoundTrip(req)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestMiddleware_Handle(t *testing.T) {
	cacheMock := mocks.CacheSvc{GetFunc: func(_ string, fn func() (any, error)) (any, error) {
		return fn()
	}}
	c := New(&cacheMock)
	c.dbg = true

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("k1", "v1")
		_, err := w.Write([]byte("something"))
		assert.NoError(t, err)
	}))

	client := http.Client{Transport: c.Middleware(http.DefaultTransport)}
	req, err := http.NewRequest("GET", ts.URL+"?k=v", http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)

	v, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "something", string(v))
	assert.Equal(t, "v1", resp.Header.Get("k1"))
	assert.Len(t, cacheMock.GetCalls(), 1)
	assert.Contains(t, cacheMock.GetCalls()[0].Key, "##"+strconv.Itoa(len(req.URL.Host))+":"+req.URL.Host+"##3:GET##")

	req, err = http.NewRequest("GET", ts.URL+"?k=v", http.NoBody)
	require.NoError(t, err)

	resp, err = client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)

	v, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "something", string(v))
	assert.Len(t, cacheMock.GetCalls(), 2)
	assert.Contains(t, cacheMock.GetCalls()[1].Key, "##"+strconv.Itoa(len(req.URL.Host))+":"+req.URL.Host+"##3:GET##")
}

func TestMiddleware_HandleMethodDisabled(t *testing.T) {
	cacheMock := mocks.CacheSvc{GetFunc: func(_ string, fn func() (any, error)) (any, error) {
		return fn()
	}}
	c := New(&cacheMock, Methods("PUT"))
	c.dbg = true

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("k1", "v1")
		_, err := w.Write([]byte("something"))
		assert.NoError(t, err)
	}))

	client := http.Client{Transport: c.Middleware(http.DefaultTransport)}
	req, err := http.NewRequest("GET", ts.URL+"?k=v", http.NoBody)
	require.NoError(t, err)

	resp, err := client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)
	assert.Empty(t, cacheMock.GetCalls())

	req, err = http.NewRequest("PUT", ts.URL+"?k=v", http.NoBody)
	require.NoError(t, err)
	resp, err = client.Do(req)
	require.NoError(t, err)
	assert.Equal(t, 200, resp.StatusCode)
	assert.Len(t, cacheMock.GetCalls(), 1)
}

func TestMiddleware_EdgeCases(t *testing.T) {

	t.Run("nil service", func(t *testing.T) {
		c := New(nil)
		req, err := http.NewRequest("GET", "http://example.com", http.NoBody)
		require.NoError(t, err)
		resp, err := c.Middleware(http.DefaultTransport).RoundTrip(req)
		require.NoError(t, err)
		assert.NotNil(t, resp)
	})

	t.Run("body read error", func(t *testing.T) {
		c := New(nil, KeyWithBody)
		errReader := &errorReader{err: errors.New("read error")}
		req, err := http.NewRequest("POST", "http://example.com", errReader)
		require.NoError(t, err)
		_, _, err = c.extractCacheKey(req)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "read error")
		assert.True(t, errReader.closed)
	})

	t.Run("body and headers", func(t *testing.T) {
		c := New(nil, KeyWithBody, KeyWithHeaders)
		body := bytes.NewBufferString("test body")
		req, err := http.NewRequest("POST", "http://example.com", body)
		require.NoError(t, err)
		req.Header.Set("Test", "value")
		key1, _, err := c.extractCacheKey(req)
		require.NoError(t, err)

		// same request but different header
		body = bytes.NewBufferString("test body")
		req, err = http.NewRequest("POST", "http://example.com", body)
		require.NoError(t, err)
		req.Header.Set("Test", "different")
		key2, _, err := c.extractCacheKey(req)
		require.NoError(t, err)

		assert.NotEqual(t, key1, key2)
	})
}

func TestMiddleware_KeyWithBody(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if r.URL.Path == "/empty" {
			_, err = fmt.Fprintf(w, "length %d, encoding %v", r.ContentLength, r.TransferEncoding)
			assert.NoError(t, err)
			return
		}
		_, err = w.Write(body)
		assert.NoError(t, err)
	}))
	defer ts.Close()

	stored, misses := map[string]any{}, 0
	svc := ServiceFunc(func(key string, fn func() (any, error)) (any, error) {
		if _, found := stored[key]; !found {
			misses++
			val, err := fn()
			if err != nil {
				return nil, err
			}
			stored[key] = val
		}
		return stored[key], nil
	})
	client := http.Client{Transport: New(svc, Methods("POST"), KeyWithBody).Middleware(http.DefaultTransport)}

	t.Run("empty body", func(t *testing.T) {
		resp, err := client.Post(ts.URL+"/empty", "text/plain", http.NoBody)
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, "length 0, encoding []", string(data))
	})

	for _, size := range []int{1, 16 * 1024, 16*1024 + 1, 100_000} {
		for _, chunked := range []bool{false, true} {
			t.Run(fmt.Sprintf("size %d, chunked %v", size, chunked), func(t *testing.T) {
				clear(stored)
				misses = 0
				for _, last := range []string{"x", "y", "x"} {
					payload := strings.Repeat("a", size-1) + last
					var body io.Reader = strings.NewReader(payload)
					if chunked {
						body = io.MultiReader(body)
					}
					resp, err := client.Post(ts.URL, "text/plain", body)
					require.NoError(t, err)
					data, err := io.ReadAll(resp.Body)
					require.NoError(t, err)
					require.NoError(t, resp.Body.Close())
					assert.Equal(t, payload, string(data))
				}
				assert.Equal(t, 2, misses, "the third response is from the cache")
			})
		}
	}
}

// the key had neither the server nor the user of an opaque URL, so different requests shared a response
func TestMiddleware_OpaqueURL(t *testing.T) {
	calls := 0
	h := New(mapService()).Middleware(middleware.RoundTripperFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}))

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
}

// a request sent again had the key of an empty body, so it could get the response of an empty request
func TestMiddleware_BodyAlreadyRead(t *testing.T) {
	newRequest := func(body string, read int) *http.Request {
		req, err := http.NewRequest("POST", "http://example.com/", strings.NewReader(body))
		require.NoError(t, err)
		_, err = io.CopyN(io.Discard, req.Body, int64(read))
		require.NoError(t, err)
		return req
	}
	unknownLength := func(req *http.Request) *http.Request {
		req.ContentLength = -1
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
		{"unknown length", []*http.Request{newRequest("", 0), unknownLength(newRequest("A", 1))}, []string{"", "A"}},
		{"sent again", []*http.Request{a, b, a, b}, []string{"A", "B", "A", "B"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			next := middleware.RoundTripperFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				_, err := io.Copy(io.Discard, req.Body)
				require.NoError(t, err)
				body, err := req.GetBody()
				require.NoError(t, err)
				return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
			})
			h := New(mapService(), Methods("POST"), KeyWithBody).Middleware(next)
			for i, req := range tt.requests {
				resp, err := h.RoundTrip(req)
				require.NoError(t, err)
				data, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				require.NoError(t, resp.Body.Close())
				assert.Equal(t, tt.want[i], string(data), "request %d", i)
			}
			assert.Equal(t, len(tt.requests), calls)
		})
	}
}

func TestMiddleware_ClosesUnsentBody(t *testing.T) {
	hit := ServiceFunc(func(string, func() (any, error)) (any, error) {
		return []byte("HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n"), nil
	})
	failed := ServiceFunc(func(string, func() (any, error)) (any, error) { return nil, errors.New("cache error") })
	keyFunc := KeyFunc(func(r *http.Request) string { return r.Host })

	tests := []struct {
		name    string
		svc     Service
		opts    []func(m *Middleware)
		wantErr string
	}{
		{name: "hit with default key", svc: hit, opts: []func(m *Middleware){Methods("POST")}},
		{name: "hit with key func", svc: hit, opts: []func(m *Middleware){Methods("POST"), keyFunc}},
		{name: "key func skips body", svc: hit, opts: []func(m *Middleware){Methods("POST"), KeyWithBody, keyFunc}},
		{name: "service error", svc: failed, opts: []func(m *Middleware){Methods("POST")}, wantErr: "cache error"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := &errorReader{err: errors.New("should not be read")}
			req, err := http.NewRequest("POST", "http://example.com", body)
			require.NoError(t, err)

			resp, err := New(tt.svc, tt.opts...).Middleware(http.DefaultTransport).RoundTrip(req)
			assert.True(t, body.closed)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, http.StatusOK, resp.StatusCode)
		})
	}
}

func TestMiddleware_CanceledRequest(t *testing.T) {
	svc := ServiceFunc(func(_ string, fn func() (any, error)) (any, error) { return fn() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	body := &errorReader{err: errors.New("body was read")}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://example.com", body)
	require.NoError(t, err)

	_, err = New(svc, Methods("POST"), KeyWithBody).Middleware(http.DefaultTransport).RoundTrip(req)
	require.ErrorIs(t, err, context.Canceled)
	assert.True(t, body.closed)
}

func TestMiddleware_NilResponseBody(t *testing.T) {
	svc := ServiceFunc(func(_ string, fn func() (any, error)) (any, error) { return fn() })
	tests := []struct {
		method string
		status int
		length int64
	}{
		{method: "GET", status: http.StatusOK},
		{method: "GET", status: http.StatusNoContent},
		{method: "HEAD", status: http.StatusOK, length: 123},
	}

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s %d", tt.method, tt.status), func(t *testing.T) {
			next := middleware.RoundTripperFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: tt.status, ContentLength: tt.length, Header: http.Header{"K1": []string{"v1"}}}, nil
			})
			req, err := http.NewRequest(tt.method, "http://example.com", http.NoBody)
			require.NoError(t, err)

			resp, err := New(svc, Methods("GET", "HEAD")).Middleware(next).RoundTrip(req)
			require.NoError(t, err)
			data, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Empty(t, data)
			assert.Equal(t, tt.status, resp.StatusCode)
			assert.Equal(t, tt.length, resp.ContentLength)
			assert.Equal(t, "v1", resp.Header.Get("K1"))
		})
	}
}

func TestMiddleware_StoredValueType(t *testing.T) {
	const stored = "HTTP/1.1 200 OK\r\nContent-Length: 4\r\n\r\nbody"
	tests := []struct {
		name    string
		value   any
		wantErr string
	}{
		{name: "bytes", value: []byte(stored)},
		{name: "string", value: stored},
		{name: "unexpected type", value: 42, wantErr: "unexpected type int"},
		{name: "nil", value: nil, wantErr: "unexpected type <nil>"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := ServiceFunc(func(string, func() (any, error)) (any, error) { return tt.value, nil })
			req, err := http.NewRequest("GET", "http://example.com", http.NoBody)
			require.NoError(t, err)

			resp, err := New(svc).Middleware(http.DefaultTransport).RoundTrip(req)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			data, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			require.NoError(t, resp.Body.Close())
			assert.Equal(t, "body", string(data))
		})
	}
}

func TestMiddleware_ClosesFailedResponse(t *testing.T) {
	body := &errorReader{err: errors.New("read error")}
	next := middleware.RoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: body}, nil
	})
	svc := ServiceFunc(func(_ string, fn func() (any, error)) (any, error) { return fn() })
	req, err := http.NewRequest("GET", "http://example.com", http.NoBody)
	require.NoError(t, err)

	_, err = New(svc).Middleware(next).RoundTrip(req)
	require.ErrorContains(t, err, "read error")
	assert.True(t, body.closed)
}

func mapService() ServiceFunc {
	stored := map[string]any{}
	return func(key string, fn func() (any, error)) (any, error) {
		if _, found := stored[key]; !found {
			val, err := fn()
			if err != nil {
				return nil, err
			}
			stored[key] = val
		}
		return stored[key], nil
	}
}

type errorReader struct {
	err    error
	closed bool
}

func (e *errorReader) Close() error {
	e.closed = true
	return nil
}

func (e *errorReader) Read(_ []byte) (n int, err error) {
	return 0, e.err
}
