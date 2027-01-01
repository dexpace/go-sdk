// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package redacterr_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"

	"github.com/dexpace/go-sdk/internal/redacterr"
)

type timeoutErr struct{ msg string }

func (e timeoutErr) Error() string { return e.msg }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return false }

type tempErr struct{ msg string }

func (e tempErr) Error() string { return e.msg }
func (tempErr) Timeout() bool   { return false }
func (tempErr) Temporary() bool { return true }

type outerSentinelErr struct {
	code string
	err  error
}

var errOuterSentinel = errors.New("outer sentinel")

func (e *outerSentinelErr) Error() string { return fmt.Sprintf("outer(%s): %v", e.code, e.err) }
func (e *outerSentinelErr) Unwrap() error { return e.err }
func (e *outerSentinelErr) Is(target error) bool {
	return target == errOuterSentinel
}

type unquotedURLErr struct {
	ue *url.Error
}

func (e *unquotedURLErr) Error() string { return "failed url=" + e.ue.URL + " err=" + e.ue.Err.Error() }
func (e *unquotedURLErr) Unwrap() error { return e.ue }

type cyclicErr struct{}

func (cyclicErr) Error() string   { return "cycle" }
func (e cyclicErr) Unwrap() error { return e }

type emptyMultiErr struct{}

func (emptyMultiErr) Error() string   { return "empty multi" }
func (emptyMultiErr) Unwrap() []error { return nil }

type uncomparableErr []string

func (e uncomparableErr) Error() string { return strings.Join(e, ":") }

func TestURLString(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		want      string
		forbidden []string
	}{
		{
			name: "empty",
			raw:  "",
			want: "",
		},
		{
			name: "clean url unchanged",
			raw:  "https://api.example.test/v1/items",
			want: "https://api.example.test/v1/items",
		},
		{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
			name:      "query secrets and userinfo",
			raw:       "https://alice:s3cret@api.example.test/v1/items?api_key=tok123&page=2",
			want:      "https://api.example.test/v1/items?api_key=REDACTED&page=REDACTED",
			forbidden: []string{"alice", "s3cret", "tok123", "page=2"},
		},
		{
			name: "already redacted is idempotent",
			raw:  "https://api.example.test/v1/items?api_key=REDACTED&page=REDACTED",
			want: "https://api.example.test/v1/items?api_key=REDACTED&page=REDACTED",
		},
		{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
			name:      "parseable url with invalid query escape drops malformed pair",
			raw:       "https://alice:s3cret@api.example.test/v1/items?api_key=tok%ZZ&ok=val",
			want:      "https://api.example.test/v1/items?ok=REDACTED",
			forbidden: []string{"alice", "s3cret", "tok", "val"},
		},
		{
			name:      "parseable url with semicolon in query drops secret",
			raw:       "https://api.example.test/v1/items?a=1;api_key=s3cret",
			want:      "https://api.example.test/v1/items",
			forbidden: []string{"s3cret"},
		},
		{
			name:      "malformed bad port without userinfo",
			raw:       "https://api.example.test:notaport/v1/items?api_key=s3cret",
			want:      "https://api.example.test:notaport/v1/items?REDACTED",
			forbidden: []string{"s3cret"},
		},
		{
			name:      "malformed bad port with userinfo query and fragment",
			raw:       "https://user:pass@api.example.test:notaport/v1/items?api_key=s3cret#access_token=tok",
			want:      "https://api.example.test:notaport/v1/items?REDACTED#REDACTED",
			forbidden: []string{"user", "pass", "s3cret", "tok"},
		},
		{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
			name:      "malformed control char in query",
			raw:       "https://user:pass@api.example.test/v1/items?api_key=s3cret\x7f",
			want:      "https://api.example.test/v1/items?REDACTED",
			forbidden: []string{"user", "pass", "s3cret"},
		},
		{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
			name:      "malformed crlf in host",
			raw:       "https://user:pass@api.example.test\r\n/v1?api_key=s3cret",
			want:      "https://api.example.test\r\n/v1?REDACTED",
			forbidden: []string{"user", "pass", "s3cret"},
		},
		{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
			name:      "malformed bad escape in path",
			raw:       "https://user:pass@api.example.test/bad%ZZpath?api_key=s3cret",
			want:      "https://api.example.test/bad%ZZpath?REDACTED",
			forbidden: []string{"user", "pass", "s3cret"},
		},
		{
			name:      "malformed password containing at sign preserves path at sign",
			raw:       "https://acct:p@ss@api.example.test:badport/users/@alice?api_key=s3cret",
			want:      "https://api.example.test:badport/users/@alice?REDACTED",
			forbidden: []string{"acct", "p@ss", "s3cret"},
		},
		{
			name:      "malformed no path slash with userinfo and query",
			raw:       "https://user:pass@api.example.test:badport?api_key=s3cret",
			want:      "https://api.example.test:badport?REDACTED",
			forbidden: []string{"user", "pass", "s3cret"},
		},
		{
			name:      "malformed scheme-relative url",
			raw:       "//user:pass@api.example.test:badport/items?api_key=s3cret",
			want:      "//api.example.test:badport/items?REDACTED",
			forbidden: []string{"user", "pass", "s3cret"},
		},
		{
			name:      "malformed schemeless userinfo url",
			raw:       "user_1:pass@api.example.test:badport/items?api_key=s3cret",
			want:      "api.example.test:badport/items?REDACTED",
			forbidden: []string{"user_1", "pass", "s3cret"},
		},
		{
			name:      "malformed missing protocol scheme",
			raw:       "://user:pass@api.example.test/items?api_key=s3cret",
			want:      "://api.example.test/items?REDACTED",
			forbidden: []string{"user", "pass", "s3cret"},
		},
		{
			name:      "malformed fragment before query",
			raw:       "https://user:pass@api.example.test:badport/items#frag?api_key=s3cret",
			want:      "https://api.example.test:badport/items#REDACTED",
			forbidden: []string{"user", "pass", "s3cret", "frag"},
		},
		{
			name:      "malformed absolute path with at sign preserves path",
			raw:       "/users/@alice/bad%ZZ?api_key=s3cret",
			want:      "/users/@alice/bad%ZZ?REDACTED",
			forbidden: []string{"s3cret"},
		},
		{
			name:      "malformed path containing scheme separator preserves path",
			raw:       "foo/http://bar@baz%ZZ?api_key=s3cret",
			want:      "foo/http://bar@baz%ZZ?REDACTED",
			forbidden: []string{"s3cret"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := redacterr.URLString(tc.raw)
			if got != tc.want {
				t.Fatalf("URLString(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			for _, bad := range tc.forbidden {
				if strings.Contains(got, bad) {
					t.Errorf("URLString(%q) = %q still contains %q", tc.raw, got, bad)
				}
			}
		})
	}
}

func TestErrorNilAndUnchanged(t *testing.T) {
	t.Parallel()

	if got := redacterr.Error(nil); got != nil {
		t.Fatalf("Error(nil) = %v, want nil", got)
	}

	plain := errors.New("connection refused")
	if got := redacterr.Error(plain); got != plain { //nolint:errorlint // intentionally checking pointer identity on untouched error
		t.Fatalf("Error(plain) changed error: got %v", got)
	}

	cleanUE := &url.Error{Op: "Get", URL: "https://api.example.test/v1/items", Err: plain}
	if got := redacterr.Error(cleanUE); got != cleanUE { //nolint:errorlint // intentionally checking pointer identity on clean *url.Error
		t.Fatalf("Error(cleanUE) allocated a new error: got %v", got)
	}

	emptyUE := &url.Error{Op: "Get", URL: "", Err: plain}
	if got := redacterr.Error(emptyUE); got != emptyUE { //nolint:errorlint // intentionally checking pointer identity on empty URL
		t.Fatalf("Error(emptyUE) allocated a new error: got %v", got)
	}

	var nilUE *url.Error
	if got := redacterr.Error(nilUE); got != nilUE { //nolint:errorlint // verifying typed nil *url.Error does not panic
		t.Fatalf("Error(nilUE) = %v, want typed nil", got)
	}

	emptyMulti := emptyMultiErr{}
	if got := redacterr.Error(emptyMulti); got != emptyMulti { //nolint:errorlint // checking untouched return on empty multi-error
		t.Fatalf("Error(emptyMulti) = %v, want original", got)
	}

	uncomp := &url.Error{Op: "Get", URL: "https://api.example.test/clean", Err: uncomparableErr{"a", "b"}}
	if got := redacterr.Error(uncomp); got != uncomp { //nolint:errorlint // verifying uncomparable inner error does not panic
		t.Fatalf("Error(uncomp) changed clean error: got %v", got)
	}
}

func TestErrorDirectURLError(t *testing.T) {
	t.Parallel()

	cause := timeoutErr{msg: "i/o timeout"}
	orig := &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
		Op:  "Get",
		URL: "https://alice:pw@api.example.test/items?api_key=s3cret&page=2",
		Err: cause,
	}

	got := redacterr.Error(orig)

	// Must remain a concrete *url.Error.
	ue, ok := got.(*url.Error) //nolint:errorlint // asserting exact concrete return type
	if !ok {
		t.Fatalf("Error returned %T, want *url.Error", got)
	}
	if ue.Op != "Get" {
		t.Errorf("Op = %q, want Get", ue.Op)
	}
	wantURL := "https://api.example.test/items?api_key=REDACTED&page=REDACTED"
	if ue.URL != wantURL {
		t.Errorf("URL = %q, want %q", ue.URL, wantURL)
	}
	for _, secret := range []string{"alice", "pw", "s3cret", "page=2"} {
		if strings.Contains(got.Error(), secret) {
			t.Errorf("Error() %q leaked %q", got.Error(), secret)
		}
	}
	if !errors.Is(got, cause) {
		t.Error("errors.Is lost underlying cause")
	}
	var ne net.Error
	if !errors.As(got, &ne) || !ne.Timeout() {
		t.Fatalf("net.Error.Timeout() = false, want true")
	}

	// Second call must be a no-op (same pointer).
	if again := redacterr.Error(got); again != got { //nolint:errorlint // checking idempotency pointer identity
		t.Fatalf("second Error() call allocated a new error")
	}
}

func TestErrorPreservesTemporary(t *testing.T) {
	t.Parallel()

	orig := &url.Error{
		Op:  "Post",
		URL: "https://api.example.test/items?token=s3cret",
		Err: tempErr{msg: "temporary failure"},
	}
	got := redacterr.Error(orig)
	ue, ok := got.(*url.Error) //nolint:errorlint // asserting concrete *url.Error
	if !ok {
		t.Fatalf("got %T, want *url.Error", got)
	}
	if !ue.Temporary() { //nolint:staticcheck // testing preservation of (*url.Error).Temporary
		t.Fatal("Temporary() = false, want true")
	}
	if strings.Contains(got.Error(), "s3cret") {
		t.Fatalf("Error() leaked secret: %q", got.Error())
	}
}

func TestErrorNestedURLError(t *testing.T) {
	t.Parallel()

	cause := errors.New("bad target")
	tests := []struct {
		name     string
		outerURL string
		innerURL string
		wantOut  string
		wantIn   string
	}{
		{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
			name:     "both dirty",
			outerURL: "https://user:pass@outer.test/a?k=outer_secret",
			innerURL: "https://inner.test/b?k=inner_secret",
			wantOut:  "https://outer.test/a?k=REDACTED",
			wantIn:   "https://inner.test/b?k=REDACTED",
		},
		{
			name:     "outer clean inner dirty",
			outerURL: "https://outer.test/clean",
			innerURL: "https://inner.test/b?k=inner_secret",
			wantOut:  "https://outer.test/clean",
			wantIn:   "https://inner.test/b?k=REDACTED",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			inner := &url.Error{Op: "Parse", URL: tc.innerURL, Err: cause}
			outer := &url.Error{Op: "Get", URL: tc.outerURL, Err: inner}
			got := redacterr.Error(outer)

			if strings.Contains(got.Error(), "secret") || strings.Contains(got.Error(), "pass") {
				t.Fatalf("Error() leaked secret: %q", got.Error())
			}
			ue, ok := got.(*url.Error) //nolint:errorlint // asserting concrete *url.Error
			if !ok {
				t.Fatalf("got %T, want *url.Error", got)
			}
			if ue.URL != tc.wantOut {
				t.Errorf("outer URL = %q, want %q", ue.URL, tc.wantOut)
			}
			var innerUE *url.Error
			if !errors.As(ue.Err, &innerUE) || innerUE.URL != tc.wantIn {
				t.Errorf("inner URL = %v, want %q", innerUE, tc.wantIn)
			}
			if !errors.Is(got, cause) {
				t.Error("errors.Is lost inner cause")
			}
		})
	}
}

func TestErrorMalformedURLError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		raw  string
	}{
		{"bad port", "https://user:pass@api.example.test:badport/items?api_key=s3cret#tok=abc"},
		{"control char", "https://user:pass@api.example.test/items?api_key=s3cret\x7f"},  //nolint:gosec // G101: synthetic URL with credentials to verify redaction
		{"bad escape", "https://user:pass@api.example.test/items%ZZ?api_key=s3cret#abc"}, //nolint:gosec // G101: synthetic URL with credentials to verify redaction
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, parseErr := url.Parse(tc.raw)
			if parseErr == nil {
				t.Fatalf("url.Parse(%q) succeeded, want error", tc.raw)
			}

			got := redacterr.Error(parseErr)
			ue, ok := got.(*url.Error) //nolint:errorlint // asserting concrete *url.Error
			if !ok {
				t.Fatalf("got %T, want *url.Error", got)
			}
			if ue.Op != "parse" {
				t.Errorf("Op = %q, want parse", ue.Op)
			}
			for _, secret := range []string{"user", "pass", "s3cret", "abc"} {
				if strings.Contains(got.Error(), secret) {
					t.Errorf("Error() %q leaked %q", got.Error(), secret)
				}
			}
		})
	}
}

func TestErrorWrappedURLError(t *testing.T) {
	t.Parallel()

	cause := timeoutErr{msg: "dial timeout"}
	origUE := &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
		Op:  "Post",
		URL: "https://user:pw@idp.example.test/oauth/token?client_secret=s3cret",
		Err: cause,
	}

	t.Run("fmt.Errorf single wrap", func(t *testing.T) {
		t.Parallel()

		wrapped := fmt.Errorf("idp failed: %w", origUE)
		got := redacterr.Error(wrapped)

		if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "pw") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		if !strings.Contains(got.Error(), "idp failed:") {
			t.Fatalf("Error() lost outer message: %q", got.Error())
		}
		if !strings.Contains(got.Error(), "client_secret=REDACTED") {
			t.Fatalf("Error() missing redacted query: %q", got.Error())
		}

		var ue *url.Error
		if !errors.As(got, &ue) {
			t.Fatal("errors.As(*url.Error) failed")
		}
		if strings.Contains(ue.URL, "s3cret") || strings.Contains(ue.URL, "pw") {
			t.Fatalf("errors.As returned unredacted *url.Error: %q", ue.URL)
		}
		if ue.Op != "Post" {
			t.Errorf("ue.Op = %q, want Post", ue.Op)
		}

		var ne net.Error
		if !errors.As(got, &ne) || !ne.Timeout() {
			t.Fatal("errors.As(net.Error) lost Timeout()")
		}
		if strings.Contains(ne.Error(), "s3cret") {
			t.Fatalf("net.Error.Error() leaked secret: %q", ne.Error())
		}

		if !errors.Is(got, cause) {
			t.Fatal("errors.Is lost inner cause")
		}

		// Idempotent on second call.
		if again := redacterr.Error(got); again != got { //nolint:errorlint // checking idempotency pointer identity
			t.Fatal("second Error() call re-wrapped already-redacted error")
		}
		// Wrapping an already-redacted error and redacting again stays clean and untouched.
		reWrapped := fmt.Errorf("caller: %w", got)
		if again := redacterr.Error(reWrapped); again != reWrapped { //nolint:errorlint // checking no redundant re-wrapping
			t.Fatal("Error() re-wrapped an already-redacted subtree")
		}
	})

	t.Run("double wrapped with custom outer type and sentinel", func(t *testing.T) {
		t.Parallel()

		outer := &outerSentinelErr{
			code: "TOKEN_ERR",
			err:  fmt.Errorf("oidc exchange: %w", origUE),
		}
		got := redacterr.Error(outer)

		if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "pw") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		if !strings.Contains(got.Error(), "outer(TOKEN_ERR):") {
			t.Fatalf("Error() lost outer prefix: %q", got.Error())
		}
		if !errors.Is(got, errOuterSentinel) {
			t.Fatal("errors.Is lost outer sentinel")
		}
		if !errors.Is(got, cause) {
			t.Fatal("errors.Is lost inner cause")
		}
		var oe *outerSentinelErr
		if !errors.As(got, &oe) || oe.code != "TOKEN_ERR" {
			t.Fatalf("errors.As(*outerSentinelErr) failed: %v", oe)
		}
		var ue *url.Error
		if !errors.As(got, &ue) || strings.Contains(ue.URL, "s3cret") {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted", ue)
		}
	})

	t.Run("unquoted url in custom wrapper", func(t *testing.T) {
		t.Parallel()

		wrapped := &unquotedURLErr{ue: origUE}
		got := redacterr.Error(wrapped)

		if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "pw") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		if !strings.Contains(got.Error(), "https://idp.example.test/oauth/token?client_secret=REDACTED") {
			t.Fatalf("Error() = %q, want redacted URL", got.Error())
		}
	})

	t.Run("wrapped malformed url with control character uses quoted replacement", func(t *testing.T) {
		t.Parallel()

		badUE := &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
			Op:  "parse",
			URL: "https://user:pw@idp.example.test/tok\x7f?client_secret=s3cret",
			Err: errors.New("invalid control character in URL"),
		}
		wrapped := fmt.Errorf("bad token url: %w", badUE)
		got := redacterr.Error(wrapped)

		if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "pw") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		var ue *url.Error
		if !errors.As(got, &ue) || strings.Contains(ue.URL, "s3cret") {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted", ue)
		}
	})

	t.Run("wrapped errors.Join containing dirty and clean errors", func(t *testing.T) {
		t.Parallel()

		cleanErr := errors.New("auxiliary error")
		wrapped := fmt.Errorf("batch failed: %w", errors.Join(origUE, cleanErr))
		got := redacterr.Error(wrapped)

		if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "pw") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		if !errors.Is(got, cause) || !errors.Is(got, cleanErr) {
			t.Fatal("errors.Is lost causes inside wrapped errors.Join")
		}
		var ue *url.Error
		if !errors.As(got, &ue) || strings.Contains(ue.URL, "s3cret") {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted", ue)
		}
	})

	t.Run("clean wrapped url error is untouched", func(t *testing.T) {
		t.Parallel()

		cleanWrapped := fmt.Errorf("idp failed: %w", &url.Error{
			Op:  "Post",
			URL: "https://idp.example.test/oauth/token",
			Err: context.DeadlineExceeded,
		})
		if got := redacterr.Error(cleanWrapped); got != cleanWrapped { //nolint:errorlint // checking untouched return
			t.Fatalf("Error() allocated for clean wrapped error: %v", got)
		}
	})
}

func TestErrorMultiAndPrefixOverlap(t *testing.T) {
	t.Parallel()

	errA := errors.New("first failure")
	errB := errors.New("second failure")
	shortUE := &url.Error{Op: "Get", URL: "https://api.example.test/x?k=s1", Err: errA}
	longUE := &url.Error{Op: "Get", URL: "https://api.example.test/x?k=s1&m=s2", Err: errB}

	t.Run("errors.Join redacts all children", func(t *testing.T) {
		t.Parallel()

		joined := errors.Join(shortUE, longUE, errA)
		got := redacterr.Error(joined)

		for _, secret := range []string{"s1", "s2"} {
			if strings.Contains(got.Error(), secret) {
				t.Errorf("Error() %q leaked %q", got.Error(), secret)
			}
		}
		if !errors.Is(got, errA) || !errors.Is(got, errB) {
			t.Fatal("errors.Is lost joined causes")
		}
		var ue *url.Error
		if !errors.As(got, &ue) || strings.Contains(ue.URL, "s1") {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted", ue)
		}
	})

	t.Run("clean errors.Join is untouched", func(t *testing.T) {
		t.Parallel()

		joined := errors.Join(errA, errB)
		if got := redacterr.Error(joined); got != joined { //nolint:errorlint // checking untouched return
			t.Fatalf("clean errors.Join was modified: %v", got)
		}
	})

	t.Run("fmt.Errorf multi-wrap preserves format and handles overlapping URL prefixes", func(t *testing.T) {
		t.Parallel()

		multi := fmt.Errorf("primary=%w; fallback=%w", shortUE, longUE)
		got := redacterr.Error(multi)

		msg := got.Error()
		for _, secret := range []string{"s1", "s2"} {
			if strings.Contains(msg, secret) {
				t.Errorf("Error() %q leaked %q", msg, secret)
			}
		}
		if !strings.Contains(msg, "primary=") || !strings.Contains(msg, "; fallback=") {
			t.Errorf("Error() lost format text: %q", msg)
		}
		if !strings.Contains(msg, "https://api.example.test/x?k=REDACTED&m=REDACTED") {
			t.Errorf("Error() clobbered longer URL: %q", msg)
		}
		if !errors.Is(got, errA) || !errors.Is(got, errB) {
			t.Fatal("errors.Is lost multi-wrap causes")
		}
		var ue *url.Error
		if !errors.As(got, &ue) || strings.Contains(ue.URL, "s1") {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted", ue)
		}
	})

	t.Run("nested overlapping unquoted URLs replace longest first", func(t *testing.T) {
		t.Parallel()

		outer := &unquotedURLErr{
			ue: &url.Error{
				Op:  "Outer",
				URL: "https://api.example.test/x?k=s1",
				Err: &unquotedURLErr{
					ue: &url.Error{
						Op:  "Inner",
						URL: "https://api.example.test/x?k=s1&m=s2",
						Err: errB,
					},
				},
			},
		}
		got := redacterr.Error(outer)
		msg := got.Error()
		for _, secret := range []string{"s1", "s2"} {
			if strings.Contains(msg, secret) {
				t.Errorf("Error() %q leaked %q", msg, secret)
			}
		}
		if !strings.Contains(msg, "https://api.example.test/x?k=REDACTED&m=REDACTED") {
			t.Errorf("Error() clobbered longer unquoted URL: %q", msg)
		}
	})
}

func TestErrorCyclicUnwrapTerminates(t *testing.T) {
	t.Parallel()

	c := cyclicErr{}
	if got := redacterr.Error(c); got != c { //nolint:errorlint // checking untouched return on cyclic error
		t.Fatalf("Error(cyclic) = %v, want original", got)
	}
}

var errCustomMultiSentinel = errors.New("custom multi sentinel")

// customJoinLikeMulti delegates Error() to errors.Join so its string output is
// identical to errors.Join, exercising concrete-type distinction in isErrorsJoin.
type customJoinLikeMulti struct {
	tag  string
	errs []error
}

func (e *customJoinLikeMulti) Error() string        { return errors.Join(e.errs...).Error() }
func (e *customJoinLikeMulti) Unwrap() []error      { return e.errs }
func (e *customJoinLikeMulti) Is(target error) bool { return target == errCustomMultiSentinel }

type singleChildMulti struct {
	tag string
	err error
}

func (e *singleChildMulti) Error() string        { return e.err.Error() }
func (e *singleChildMulti) Unwrap() []error      { return []error{e.err} }
func (e *singleChildMulti) Is(target error) bool { return target == errCustomMultiSentinel }

func TestErrorCustomMultiPreservesTypeAndIs(t *testing.T) {
	t.Parallel()

	cause := errors.New("dial refused")
	dirtyUE := &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
		Op:  "Get",
		URL: "https://user:pass@api.example.test/x?api_key=s3cret",
		Err: cause,
	}

	t.Run("multi-child custom error delegating Error to errors.Join", func(t *testing.T) {
		t.Parallel()

		orig := &customJoinLikeMulti{tag: "batch-1", errs: []error{dirtyUE, errors.New("extra")}}
		got := redacterr.Error(orig)

		for _, secret := range []string{"user", "pass", "s3cret"} {
			if strings.Contains(got.Error(), secret) {
				t.Errorf("Error() %q leaked %q", got.Error(), secret)
			}
		}
		var cm *customJoinLikeMulti
		if !errors.As(got, &cm) || cm.tag != "batch-1" {
			t.Fatalf("errors.As(*customJoinLikeMulti) failed: %v", cm)
		}
		if !errors.Is(got, errCustomMultiSentinel) {
			t.Error("errors.Is lost custom multi sentinel")
		}
		if !errors.Is(got, cause) {
			t.Error("errors.Is lost inner cause")
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue.URL != "https://api.example.test/x?api_key=REDACTED" {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted URL", ue)
		}
	})

	t.Run("single-child custom Unwrap()[]error returning child Error()", func(t *testing.T) {
		t.Parallel()

		orig := &singleChildMulti{tag: "single-1", err: dirtyUE}
		got := redacterr.Error(orig)

		if strings.Contains(got.Error(), "s3cret") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		var sc *singleChildMulti
		if !errors.As(got, &sc) || sc.tag != "single-1" {
			t.Fatalf("errors.As(*singleChildMulti) failed: %v", sc)
		}
		if !errors.Is(got, errCustomMultiSentinel) {
			t.Error("errors.Is lost custom sentinel")
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue.URL != "https://api.example.test/x?api_key=REDACTED" {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted URL", ue)
		}
	})
}

func TestErrorPreservesDFSOrderWithCleanBeforeDirty(t *testing.T) {
	t.Parallel()

	cleanCause1 := errors.New("clean-1")
	cleanCause2 := errors.New("clean-2")
	dirtyCause := errors.New("dirty")

	cleanUE1 := &url.Error{Op: "Get", URL: "https://clean1.example.test/a", Err: cleanCause1}
	cleanUE2 := &url.Error{Op: "Head", URL: "https://clean2.example.test/b", Err: cleanCause2}
	dirtyUE := &url.Error{Op: "Post", URL: "https://dirty.example.test/c?api_key=s3cret", Err: dirtyCause}

	t.Run("one clean before dirty", func(t *testing.T) {
		t.Parallel()

		wrapped := fmt.Errorf("batch: %w", errors.Join(cleanUE1, dirtyUE))
		got := redacterr.Error(wrapped)

		if strings.Contains(got.Error(), "s3cret") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		if !strings.Contains(got.Error(), "api_key=REDACTED") {
			t.Fatalf("Error() missing redacted query: %q", got.Error())
		}
		var ue *url.Error
		if !errors.As(got, &ue) {
			t.Fatal("errors.As(*url.Error) failed")
		}
		if ue != cleanUE1 {
			t.Fatalf("errors.As(*url.Error) returned %v, want cleanUE1 first in DFS order", ue)
		}
		if !errors.Is(got, cleanCause1) || !errors.Is(got, dirtyCause) {
			t.Error("errors.Is lost causes")
		}
	})

	t.Run("two clean before dirty", func(t *testing.T) {
		t.Parallel()

		wrapped := fmt.Errorf("batch: %w", errors.Join(cleanUE1, cleanUE2, dirtyUE))
		got := redacterr.Error(wrapped)

		if strings.Contains(got.Error(), "s3cret") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue != cleanUE1 {
			t.Fatalf("errors.As(*url.Error) = %v, want cleanUE1 first", ue)
		}
	})

	t.Run("all clean stays untouched", func(t *testing.T) {
		t.Parallel()

		wrapped := fmt.Errorf("batch: %w", errors.Join(cleanUE1, cleanUE2))
		if got := redacterr.Error(wrapped); got != wrapped { //nolint:errorlint // checking untouched return when all clean
			t.Fatalf("Error() modified clean wrapped multi-error: %v", got)
		}
	})
}

type asOnlyErr struct {
	tag string
	ue  *url.Error
}

func (e *asOnlyErr) Error() string { return "as-only(" + e.tag + "): " + e.ue.Error() }

func (e *asOnlyErr) As(target any) bool {
	if p, ok := target.(**url.Error); ok {
		*p = e.ue
		return true
	}
	return false
}

type asAndMultiErr struct {
	tag  string
	ue   *url.Error
	errs []error
}

func (e *asAndMultiErr) Error() string   { return "as-multi(" + e.tag + "): " + e.ue.Error() }
func (e *asAndMultiErr) Unwrap() []error { return e.errs }

func (e *asAndMultiErr) As(target any) bool {
	if p, ok := target.(**url.Error); ok {
		*p = e.ue
		return true
	}
	return false
}

type asAndUnwrapSameErr struct {
	ue *url.Error
}

func (e *asAndUnwrapSameErr) Error() string { return "as-and-unwrap: " + e.ue.Error() }
func (e *asAndUnwrapSameErr) Unwrap() error { return e.ue }

func (e *asAndUnwrapSameErr) As(target any) bool {
	if p, ok := target.(**url.Error); ok {
		*p = e.ue
		return true
	}
	return false
}

func TestErrorExposingURLErrorViaAs(t *testing.T) {
	t.Parallel()

	cause := timeoutErr{msg: "i/o timeout"}
	dirtyUE := &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
		Op:  "Get",
		URL: "https://user:pass@api.example.test/as?api_key=s3cret",
		Err: cause,
	}

	t.Run("direct As-only error is redacted", func(t *testing.T) {
		t.Parallel()

		orig := &asOnlyErr{tag: "direct", ue: dirtyUE}
		got := redacterr.Error(orig)

		for _, secret := range []string{"user", "pass", "s3cret"} {
			if strings.Contains(got.Error(), secret) {
				t.Errorf("Error() %q leaked %q", got.Error(), secret)
			}
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue.URL != "https://api.example.test/as?api_key=REDACTED" {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted URL", ue)
		}
		var ae *asOnlyErr
		if !errors.As(got, &ae) || ae.tag != "direct" {
			t.Fatalf("errors.As(*asOnlyErr) failed: %v", ae)
		}
		if !errors.Is(got, cause) {
			t.Error("errors.Is lost inner cause")
		}
		var ne net.Error
		if !errors.As(got, &ne) || !ne.Timeout() {
			t.Error("net.Error.Timeout() = false, want true")
		}
	})

	t.Run("clean As-only error is untouched", func(t *testing.T) {
		t.Parallel()

		orig := &asOnlyErr{
			tag: "clean",
			ue:  &url.Error{Op: "Get", URL: "https://api.example.test/clean", Err: cause},
		}
		if got := redacterr.Error(orig); got != orig { //nolint:errorlint // checking untouched return
			t.Fatalf("clean As-only error was modified: %v", got)
		}
	})

	t.Run("wrapped As-only error is redacted", func(t *testing.T) {
		t.Parallel()

		orig := fmt.Errorf("outer: %w", &asOnlyErr{tag: "wrapped", ue: dirtyUE})
		got := redacterr.Error(orig)

		if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "pass") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue.URL != "https://api.example.test/as?api_key=REDACTED" {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted URL", ue)
		}
		var ae *asOnlyErr
		if !errors.As(got, &ae) || ae.tag != "wrapped" {
			t.Fatalf("errors.As(*asOnlyErr) failed: %v", ae)
		}
	})

	t.Run("custom error with both As and clean Unwrap()[]error", func(t *testing.T) {
		t.Parallel()

		aux := errors.New("aux")
		orig := &asAndMultiErr{tag: "both-multi", ue: dirtyUE, errs: []error{aux}}
		got := redacterr.Error(orig)

		if strings.Contains(got.Error(), "s3cret") || strings.Contains(got.Error(), "pass") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue.URL != "https://api.example.test/as?api_key=REDACTED" {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted URL", ue)
		}
		var am *asAndMultiErr
		if !errors.As(got, &am) || am.tag != "both-multi" {
			t.Fatalf("errors.As(*asAndMultiErr) failed: %v", am)
		}
		if !errors.Is(got, aux) || !errors.Is(got, cause) {
			t.Error("errors.Is lost causes")
		}
	})

	t.Run("custom error with both As and Unwrap returning same *url.Error", func(t *testing.T) {
		t.Parallel()

		orig := &asAndUnwrapSameErr{ue: dirtyUE}
		got := redacterr.Error(orig)

		if strings.Contains(got.Error(), "s3cret") {
			t.Fatalf("Error() leaked secret: %q", got.Error())
		}
		var ue *url.Error
		if !errors.As(got, &ue) || ue.URL != "https://api.example.test/as?api_key=REDACTED" {
			t.Fatalf("errors.As(*url.Error) = %v, want redacted URL", ue)
		}
	})
}
