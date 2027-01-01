// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package httperr_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/dexpace/go-sdk/httperr"
)

func newReq() *http.Request {
	return &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: "https", Host: "api.example.test", Path: "/things"},
	}
}

// timeoutErr is a net.Error reporting a timeout.
type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return false }

func TestFromErrorNil(t *testing.T) {
	t.Parallel()

	if got := httperr.FromError(nil, newReq()); got != nil {
		t.Fatalf("FromError(nil) = %v, want nil", got)
	}
}

func TestFromErrorPassesThroughContextErrors(t *testing.T) {
	t.Parallel()

	wrapped := &url.Error{Op: "Get", URL: "https://x", Err: context.Canceled}
	got := httperr.FromError(wrapped, newReq())

	var te *httperr.TransportError
	if errors.As(got, &te) {
		t.Fatal("context error must NOT be wrapped as *TransportError")
	}
	if !errors.Is(got, context.Canceled) {
		t.Fatalf("FromError lost context.Canceled: %v", got)
	}
}

func TestFromErrorWrapsTransportFailure(t *testing.T) {
	t.Parallel()

	cause := errors.New("dial tcp: connection refused")
	got := httperr.FromError(cause, newReq())

	var te *httperr.TransportError
	if !errors.As(got, &te) {
		t.Fatalf("FromError = %T, want *TransportError", got)
	}
	if te.Method != http.MethodGet {
		t.Fatalf("Method = %q, want GET", te.Method)
	}
	if te.URL != "https://api.example.test/things" {
		t.Fatalf("URL = %q, want the redacted request URL", te.URL)
	}
	if !errors.Is(got, cause) {
		t.Fatal("Unwrap must reach the underlying cause")
	}
}

func TestTransportErrorDoesNotLeakURLInMessage(t *testing.T) {
	t.Parallel()

	// net/http surfaces a *url.Error whose Error() embeds the full raw URL,
	// including query secrets. TransportError.Error() must not reproduce it.
	cause := &url.Error{
		Op:  "Get",
		URL: "https://api.example.test/things?token=SECRET",
		Err: errors.New("dial tcp: connection refused"),
	}
	req := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: "https", Host: "api.example.test", Path: "/things", RawQuery: "token=SECRET"},
	}
	te := httperr.FromError(cause, req)

	msg := te.Error()
	if strings.Contains(msg, "SECRET") {
		t.Fatalf("Error() leaked the query secret: %q", msg)
	}
	if !strings.Contains(msg, "connection refused") {
		t.Fatalf("Error() should include the underlying cause: %q", msg)
	}
	// Unwrap must remain lossless: the original cause is still reachable.
	if !errors.Is(te, cause) {
		t.Fatal("Unwrap must still reach the original *url.Error cause")
	}
}

func TestTransportErrorTimeout(t *testing.T) {
	t.Parallel()

	timeout := httperr.FromError(timeoutErr{}, newReq())
	var te *httperr.TransportError
	if !errors.As(timeout, &te) || !te.Timeout() {
		t.Fatal("Timeout() should be true for a net.Error timeout cause")
	}

	plain := httperr.FromError(errors.New("nope"), newReq())
	var te2 *httperr.TransportError
	if !errors.As(plain, &te2) || te2.Timeout() {
		t.Fatal("Timeout() should be false for a non-net cause")
	}
}

func TestFromErrorRedactsContextErrorURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		cause error
	}{
		{"canceled", context.Canceled},
		{"deadline exceeded", context.DeadlineExceeded},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			raw := &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
				Op:  "Get",
				URL: "https://user:pass@api.example.test/things?api_key=s3cret",
				Err: tc.cause,
			}
			got := httperr.FromError(raw, newReq())

			var te *httperr.TransportError
			if errors.As(got, &te) {
				t.Fatal("context error must NOT be wrapped as *TransportError")
			}
			if !errors.Is(got, tc.cause) {
				t.Fatalf("FromError lost %v: %v", tc.cause, got)
			}
			for _, secret := range []string{"user", "pass", "s3cret"} {
				if strings.Contains(got.Error(), secret) {
					t.Errorf("Error() %q leaked %q", got.Error(), secret)
				}
			}
			var ue *url.Error
			if !errors.As(got, &ue) {
				t.Fatalf("errors.As(*url.Error) failed on %T", got)
			}
			if ue.Op != "Get" {
				t.Errorf("ue.Op = %q, want Get", ue.Op)
			}
			if ue.URL != "https://api.example.test/things?api_key=REDACTED" {
				t.Errorf("ue.URL = %q, want redacted URL", ue.URL)
			}
		})
	}
}

func TestTransportErrorRedactsNestedURLErrorInMessage(t *testing.T) {
	t.Parallel()

	innerCause := errors.New("bad redirect target")
	innerUE := &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
		Op:  "Parse",
		URL: "https://user:pass@cdn.example.test/file?sig=INNER_SECRET",
		Err: innerCause,
	}
	outerUE := &url.Error{
		Op:  "Get",
		URL: "https://api.example.test/things?token=OUTER_SECRET",
		Err: innerUE,
	}
	req := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: "https", Host: "api.example.test", Path: "/things", RawQuery: "token=OUTER_SECRET"},
	}

	got := httperr.FromError(outerUE, req)
	msg := got.Error()
	for _, secret := range []string{"OUTER_SECRET", "INNER_SECRET", "user", "pass"} {
		if strings.Contains(msg, secret) {
			t.Errorf("Error() %q leaked %q", msg, secret)
		}
	}
	if !strings.Contains(msg, "sig=REDACTED") {
		t.Errorf("Error() %q missing redacted inner query", msg)
	}
	if !strings.Contains(msg, "bad redirect target") {
		t.Errorf("Error() %q missing inner cause text", msg)
	}
	// Lossless unwrap must remain intact for direct FromError callers.
	if !errors.Is(got, outerUE) || !errors.Is(got, innerCause) {
		t.Error("Unwrap must still reach both outerUE and innerCause")
	}
}
