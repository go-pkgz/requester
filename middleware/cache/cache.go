// Package cache implements middleware for response caching. Request's component used as a key.
package cache

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httputil"
	"slices"
	"strings"

	"github.com/go-pkgz/requester/middleware"
	"github.com/go-pkgz/requester/middleware/internal/cachekey"
)

// Middleware for caching responses. The key cache generated from request.
type Middleware struct {
	Service

	allowedMethods []string
	keyFunc        func(r *http.Request) string
	keyComponents  struct {
		body    bool
		headers struct {
			enabled bool
			include []string
			exclude []string
		}
	}

	dbg bool
}

// Service defines loading cache interface to be used for caching, matching github.com/go-pkgz/lcw interface
type Service interface {
	Get(key string, fn func() (any, error)) (any, error)
}

// ServiceFunc is an adapter to allow the use of an ordinary functions as the loading cache.
type ServiceFunc func(key string, fn func() (any, error)) (any, error)

// Get and/or fill the cached value for a given key
func (c ServiceFunc) Get(key string, fn func() (any, error)) (any, error) {
	return c(key, fn)
}

// New makes cache middleware for given cache.Service and optional set of params
// By default allowed methods limited to GET only and key made from the request's URL, host and method
func New(svc Service, opts ...func(m *Middleware)) *Middleware {
	res := Middleware{Service: svc, allowedMethods: []string{"GET"}}
	for _, opt := range opts {
		opt(&res)
	}
	return &res
}

// Middleware is the middleware wrapper injecting external cache.Service (LoadingCache) into the call chain.
// Key extracted from the request and options defines what part of request should be used for key and what method
// are allowed for caching.
func (m *Middleware) Middleware(next http.RoundTripper) http.RoundTripper {
	fn := func(req *http.Request) (*http.Response, error) {
		if m.Service == nil || !containsFold(m.allowedMethods, req.Method) {
			return next.RoundTrip(req)
		}

		key, cacheable, err := m.extractCacheKey(req)
		if err != nil {
			return nil, fmt.Errorf("cache key: %w", err)
		}
		if !cacheable {
			return next.RoundTrip(req)
		}

		sent := false
		cachedResp, err := m.Get(key, func() (any, error) {
			sent = true
			resp, tripErr := next.RoundTrip(req)
			if tripErr != nil {
				return nil, fmt.Errorf("cache: transport error: %w", tripErr)
			}
			if resp.Request == nil {
				resp.Request = req // tells the dump that a response to HEAD has a length but no body
			}
			dump, dumpErr := httputil.DumpResponse(resp, true)
			if dumpErr != nil {
				if resp.Body != nil {
					_ = resp.Body.Close() // the dump leaves the body open if reading it fails
				}
				return nil, fmt.Errorf("cache: failed to read response: %w", dumpErr)
			}
			return dump, nil
		})
		if !sent && req.Body != nil {
			_ = req.Body.Close() // a round tripper must close the body even if the request is not sent
		}

		if err != nil {
			return nil, fmt.Errorf("cache read for %s: %w", key, err)
		}

		var body []byte
		switch v := cachedResp.(type) {
		case []byte:
			body = v
		case string: // redis returns stored bytes as a string
			body = []byte(v)
		default:
			return nil, fmt.Errorf("cache read for %s: unexpected type %T", key, v)
		}
		return http.ReadResponse(bufio.NewReader(bytes.NewReader(body)), req)
	}
	return middleware.RoundTripperFunc(fn)
}

// extractCacheKey makes a key of the request, cacheable is false if the body looks already read and the key can be the one
// of another request
func (m *Middleware) extractCacheKey(req *http.Request) (key string, cacheable bool, err error) {
	bkey, cacheable, err := cachekey.ReadBody(req, m.keyComponents.body && m.keyFunc == nil)
	if err != nil {
		return "", false, fmt.Errorf("cache: failed to read body: %w", err)
	}
	if !cacheable {
		return "", false, nil
	}

	if m.keyFunc != nil {
		key = m.keyFunc(req)
	} else {
		var hkey string
		if m.keyComponents.headers.enabled {
			hkey = cachekey.Headers(req.Header, m.headerAllowed)
		}
		plain, opaque := cachekey.URL(req.URL)
		fields := []string{plain, cachekey.Host(req), req.Method, hkey, bkey}
		if opaque != "" { // keep the five fields of ordinary URLs in persistent caches
			fields = append(fields, opaque)
		}

		// every part goes in as a length-prefixed field, so a value of one part can't be read as another one
		parts := make([]string, 0, len(fields))
		for _, part := range fields {
			parts = append(parts, fmt.Sprintf("%d:%s", len(part), part))
		}
		key = strings.Join(parts, "##")
	}
	if m.dbg { // dbg for testing only, keeps the key human-readable
		return key, true, nil
	}

	return fmt.Sprintf("%x", sha256.Sum256([]byte(key))), true, nil
}

func (m *Middleware) headerAllowed(key string) bool {
	headers := m.keyComponents.headers
	if len(headers.include) > 0 {
		return containsFold(headers.include, key)
	}
	return !containsFold(headers.exclude, key)
}

func containsFold(values []string, key string) bool {
	return slices.ContainsFunc(values, func(v string) bool { return strings.EqualFold(v, key) })
}
