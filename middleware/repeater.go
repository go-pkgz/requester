package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
)

// RepeaterSvc defines repeater interface
type RepeaterSvc interface {
	Do(ctx context.Context, fun func() error, errs ...error) (err error)
}

// Repeater sets middleware with provided RepeaterSvc to retry failed requests
func Repeater(repeater RepeaterSvc, failOnCodes ...int) RoundTripperHandler {

	return func(next http.RoundTripper) http.RoundTripper {

		fn := func(req *http.Request) (*http.Response, error) {
			if repeater == nil {
				return next.RoundTrip(req)
			}

			var resp *http.Response
			var err error
			// http.Client ignores a response returned with an error, so the last failed one is closed too
			fail := func(e error) error {
				if resp != nil && resp.Body != nil {
					_ = resp.Body.Close()
				}
				return e
			}
			e := repeater.Do(req.Context(), func() error {
				resp, err = next.RoundTrip(req)
				if err != nil {
					return fail(err)
				}
				// no explicit codes provided, fail on any 4xx or 5xx
				if len(failOnCodes) == 0 && resp.StatusCode >= 400 {
					return fail(errors.New(resp.Status))
				}
				// fail on provided codes only
				if slices.Contains(failOnCodes, resp.StatusCode) {
					return fail(errors.New(resp.Status))
				}
				return nil
			})
			if e != nil {
				return resp, fmt.Errorf("repeater: %w", e)
			}
			return resp, nil
		}
		return RoundTripperFunc(fn)
	}
}
