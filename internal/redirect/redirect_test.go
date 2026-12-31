// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package redirect

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	return u
}

func TestSameOrigin(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		a    *url.URL
		b    *url.URL
		want bool
	}{
		{
			name: "identical https",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    mustParseURL(t, "https://example.com/b?x=1"),
			want: true,
		},
		{
			name: "ascii case fold scheme and host",
			a:    mustParseURL(t, "HTTPS://Example.COM/a"),
			b:    mustParseURL(t, "https://example.com/b"),
			want: true,
		},
		{
			name: "https default port 443 normalized",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    mustParseURL(t, "https://example.com:443/b"),
			want: true,
		},
		{
			name: "http default port 80 normalized",
			a:    mustParseURL(t, "http://example.com:80/a"),
			b:    mustParseURL(t, "http://example.com/b"),
			want: true,
		},
		{
			name: "explicit matching non-default port",
			a:    mustParseURL(t, "https://example.com:8443/a"),
			b:    mustParseURL(t, "https://EXAMPLE.COM:8443/b"),
			want: true,
		},
		{
			name: "explicit non-default port mismatch",
			a:    mustParseURL(t, "https://example.com:8443/a"),
			b:    mustParseURL(t, "https://example.com:9443/b"),
			want: false,
		},
		{
			name: "default vs non-default port mismatch",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    mustParseURL(t, "https://example.com:8443/b"),
			want: false,
		},
		{
			name: "https port 80 vs default 443",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    mustParseURL(t, "https://example.com:80/b"),
			want: false,
		},
		{
			name: "scheme mismatch",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    mustParseURL(t, "http://example.com/a"),
			want: false,
		},
		{
			name: "subdomain is different origin",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    mustParseURL(t, "https://sub.example.com/a"),
			want: false,
		},
		{
			name: "parent domain is different origin",
			a:    mustParseURL(t, "https://sub.example.com/a"),
			b:    mustParseURL(t, "https://example.com/a"),
			want: false,
		},
		{
			name: "sibling subdomains are different origins",
			a:    mustParseURL(t, "https://a.example.com/a"),
			b:    mustParseURL(t, "https://b.example.com/a"),
			want: false,
		},
		{
			name: "trailing dot is not stripped",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    mustParseURL(t, "https://example.com./a"),
			want: false,
		},
		{
			name: "kelvin sign does not fold to lowercase k",
			a:    &url.URL{Scheme: "https", Host: "k.example.com"},
			b:    &url.URL{Scheme: "https", Host: "\u212A.example.com"},
			want: false,
		},
		{
			name: "kelvin sign does not fold to uppercase K",
			a:    &url.URL{Scheme: "https", Host: "K.example.com"},
			b:    &url.URL{Scheme: "https", Host: "\u212A.example.com"},
			want: false,
		},
		{
			name: "long s does not fold to lowercase s",
			a:    &url.URL{Scheme: "https", Host: "s.example.com"},
			b:    &url.URL{Scheme: "https", Host: "\u017F.example.com"},
			want: false,
		},
		{
			name: "long s does not fold to uppercase S",
			a:    &url.URL{Scheme: "https", Host: "S.example.com"},
			b:    &url.URL{Scheme: "https", Host: "\u017F.example.com"},
			want: false,
		},
		{
			name: "ipv6 default port normalized",
			a:    mustParseURL(t, "https://[::1]/a"),
			b:    mustParseURL(t, "https://[::1]:443/b"),
			want: true,
		},
		{
			name: "ipv6 ascii hex case fold",
			a:    mustParseURL(t, "https://[2001:DB8::1]/a"),
			b:    mustParseURL(t, "https://[2001:db8::1]:443/b"),
			want: true,
		},
		{
			name: "ipv6 port mismatch",
			a:    mustParseURL(t, "https://[::1]:8443/a"),
			b:    mustParseURL(t, "https://[::1]:9443/b"),
			want: false,
		},
		{
			name: "ipv6 address mismatch",
			a:    mustParseURL(t, "https://[::1]/a"),
			b:    mustParseURL(t, "https://[::2]/a"),
			want: false,
		},
		{
			name: "nil URL fails closed",
			a:    mustParseURL(t, "https://example.com/a"),
			b:    nil,
			want: false,
		},
		{
			name: "empty scheme fails closed",
			a:    &url.URL{Host: "example.com"},
			b:    &url.URL{Host: "example.com"},
			want: false,
		},
		{
			name: "empty host fails closed",
			a:    mustParseURL(t, "file:///etc/hosts"),
			b:    mustParseURL(t, "file:///etc/hosts"),
			want: false,
		},
		{
			name: "non-http scheme without ports matches",
			a:    mustParseURL(t, "ftp://example.com/a"),
			b:    mustParseURL(t, "ftp://EXAMPLE.COM/b"),
			want: true,
		},
		{
			name: "non-http scheme does not normalize default port",
			a:    mustParseURL(t, "ftp://example.com/a"),
			b:    mustParseURL(t, "ftp://example.com:21/b"),
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sameOrigin(tc.a, tc.b); got != tc.want {
				t.Fatalf("sameOrigin(%v, %v) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func makeReq(t *testing.T, rawURL string, hdr http.Header) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("http.NewRequest(%q): %v", rawURL, err)
	}
	if hdr != nil {
		req.Header = hdr.Clone()
	}
	return req
}

// The headers a redirect to another origin always keeps, keeps while the method
// stays the same, and never keeps. All are canonical except for "accept" and
// "x-lower-secret", which verify that keys are canonicalized.
var (
	describingHeaders = []string{
		"Accept",
		"Accept-Encoding",
		"Accept-Language",
		"Cache-Control",
		"Content-Encoding",
		"Content-Language",
		"Content-Type",
		"Last-Event-Id",
		"Range",
		"User-Agent",
		"accept",
	}
	qualifyingHeaders = []string{
		"Content-Digest",
		"Content-Disposition",
		"Content-Md5",
		"Content-Range",
		"Digest",
		"Idempotency-Key",
		"If-Match",
		"If-Modified-Since",
		"If-None-Match",
		"If-Range",
		"If-Unmodified-Since",
		"Repr-Digest",
		"X-Http-Method",
		"X-Http-Method-Override",
		"X-Idempotency-Key",
		"X-Method-Override",
	}
	strippedHeaders = []string{
		"Authorization",
		"Baggage",
		"Content-Length",
		"Cookie",
		"Date",
		"Proxy-Authorization",
		"Referer",
		"Traceparent",
		"Tracestate",
		"X-Api-Key",
		"X-Custom-Header",
		"x-lower-secret",
	}
)

// fullTestHeaders sets every listed header to "value".
func fullTestHeaders() http.Header {
	h := http.Header{}
	for _, k := range slices.Concat(describingHeaders, qualifyingHeaders, strippedHeaders) {
		h[k] = []string{"value"}
	}
	return h
}

func TestWrapCheckRedirectHeaderFiltering(t *testing.T) {
	t.Parallel()

	type hop struct{ method, url string }
	cases := []struct {
		name string
		hops []hop // the last one is the request that CheckRedirect judges
		want [][]string
	}{
		{
			name: "same origin keeps everything",
			hops: []hop{{"GET", "https://api.example.com:443/a"}, {"GET", "https://API.EXAMPLE.COM/b"}},
			want: [][]string{describingHeaders, qualifyingHeaders, strippedHeaders},
		},
		{
			name: "same origin keeps everything on a changed method",
			hops: []hop{{"POST", "https://api.example.com/a"}, {"GET", "https://api.example.com/b"}},
			want: [][]string{describingHeaders, qualifyingHeaders, strippedHeaders},
		},
		{
			name: "another origin",
			hops: []hop{{"PUT", "https://api.example.com/a"}, {"PUT", "https://sub.api.example.com/b"}},
			want: [][]string{describingHeaders, qualifyingHeaders},
		},
		{
			name: "another origin, the empty method is GET",
			hops: []hop{{"", "https://api.example.com/a"}, {"GET", "https://other.example.com/b"}},
			want: [][]string{describingHeaders, qualifyingHeaders},
		},
		{
			name: "another origin, the empty method is kept",
			hops: []hop{{"", "https://api.example.com/a"}, {"", "https://other.example.com/b"}},
			want: [][]string{describingHeaders, qualifyingHeaders},
		},
		{
			name: "another origin, a write turned into a GET",
			hops: []hop{{"PUT", "https://api.example.com/a"}, {"GET", "https://other.example.com/b"}},
			want: [][]string{describingHeaders},
		},
		{
			name: "another origin, the method changed on an earlier hop",
			hops: []hop{{"POST", "https://api.example.com/a"}, {"GET", "https://api.example.com/b"}, {"GET", "https://other.example.com/c"}},
			want: [][]string{describingHeaders},
		},
		{
			name: "a second hop on the other origin",
			hops: []hop{{"GET", "https://api.example.com/a"}, {"GET", "https://other.example.com/b"}, {"GET", "https://other.example.com/c"}},
			want: [][]string{describingHeaders, qualifyingHeaders},
		},
		{
			name: "a hop back to the first origin",
			hops: []hop{{"GET", "https://api.example.com/a"}, {"GET", "https://other.example.com/b"}, {"GET", "https://api.example.com/c"}},
			want: [][]string{describingHeaders, qualifyingHeaders},
		},
		{
			name: "a second hop after coming back",
			hops: []hop{{"GET", "https://api.example.com/a"}, {"GET", "https://other.example.com/b"}, {"GET", "https://api.example.com/c"}, {"GET", "https://api.example.com/d"}},
			want: [][]string{describingHeaders, qualifyingHeaders},
		},
		{
			name: "a hop back when the chain left late",
			hops: []hop{{"GET", "https://api.example.com/a"}, {"GET", "https://api.example.com/b"}, {"GET", "https://other.example.com/c"}, {"GET", "https://api.example.com/d"}},
			want: [][]string{describingHeaders, qualifyingHeaders},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reqs := make([]*http.Request, len(tc.hops))
			for i, h := range tc.hops {
				reqs[i] = makeReq(t, h.url, fullTestHeaders())
				reqs[i].Method = h.method
			}
			req, via := reqs[len(reqs)-1], reqs[:len(reqs)-1]
			if err := WrapCheckRedirect(nil)(req, via); err != nil {
				t.Fatalf("check: %v", err)
			}

			got := slices.Sorted(maps.Keys(req.Header))
			want := slices.Sorted(slices.Values(slices.Concat(tc.want...)))
			if !slices.Equal(got, want) {
				t.Errorf("headers = %q\nwant %q", got, want)
			}
			if len(via[0].Header) != len(fullTestHeaders()) {
				t.Error("the first request lost a header")
			}
		})
	}
}

func TestWrapCheckRedirectHTTPSDowngrade(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		via       []string
		target    string
		wantError bool
	}{
		{
			name:      "https to http refused",
			via:       []string{"https://api.example.com/start"},
			target:    "http://api.example.com/plain?secret=topsecret",
			wantError: true,
		},
		{
			name:      "uppercase HTTPS to http refused",
			via:       []string{"HTTPS://api.example.com/start"},
			target:    "http://other.example.com/plain?secret=topsecret",
			wantError: true,
		},
		{
			name:      "https to https to http refused",
			via:       []string{"https://a.example.com/1", "https://b.example.com/2"},
			target:    "http://c.example.com/3?secret=topsecret",
			wantError: true,
		},
		{
			name:      "http to https to http refused",
			via:       []string{"http://a.example.com/1", "https://b.example.com/2"},
			target:    "http://c.example.com/3?secret=topsecret",
			wantError: true,
		},
		{
			name:      "https to ftp refused",
			via:       []string{"https://a.example.com/1"},
			target:    "ftp://a.example.com/file?secret=topsecret",
			wantError: true,
		},
		{
			name:      "http to http allowed",
			via:       []string{"http://a.example.com/1"},
			target:    "http://b.example.com/2",
			wantError: false,
		},
		{
			name:      "http to https allowed",
			via:       []string{"http://a.example.com/1"},
			target:    "https://b.example.com/2",
			wantError: false,
		},
		{
			name:      "https to uppercase HTTPS allowed",
			via:       []string{"https://a.example.com/1"},
			target:    "HTTPS://b.example.com/2",
			wantError: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check := WrapCheckRedirect(nil)
			via := make([]*http.Request, len(tc.via))
			for i, raw := range tc.via {
				via[i] = makeReq(t, raw, nil)
			}
			target := makeReq(t, tc.target, http.Header{"X-Api-Key": {"secret"}})

			err := check(target, via)
			if tc.wantError {
				if !errors.Is(err, ErrHTTPSDowngrade) {
					t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
				}
				if strings.Contains(err.Error(), "topsecret") || strings.Contains(err.Error(), tc.target) {
					t.Fatalf("error message leaked target URL or secret: %q", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := target.Header.Get("X-Api-Key"); got != "" {
				t.Fatalf("cross-origin allowed redirect still carried X-Api-Key = %q", got)
			}
		})
	}
}

func TestWrapCheckRedirectJudgesTheURLTheCallbackLeaves(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		location string
		scheme   string
		want     error
	}{
		{"http upgraded to https is followed", "http://api.example.com/next", "https", nil},
		{"https downgraded to http is refused", "https://api.example.com/next", "http", ErrHTTPSDowngrade},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check := WrapCheckRedirect(func(req *http.Request, _ []*http.Request) error {
				req.URL.Scheme = tc.scheme
				return nil
			})
			via := []*http.Request{makeReq(t, "https://api.example.com/start", nil)}
			if err := check(makeReq(t, tc.location, nil), via); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestWrapCheckRedirectCallbackOrderAndDefaultCap(t *testing.T) {
	t.Parallel()

	t.Run("custom callback runs after stripping and can restore header", func(t *testing.T) {
		t.Parallel()
		var sawStripped bool
		check := WrapCheckRedirect(func(req *http.Request, via []*http.Request) error {
			sawStripped = req.Header.Get("X-Api-Key") == ""
			if req.URL.Hostname() == "trusted.example.com" {
				req.Header.Set("X-Api-Key", via[0].Header.Get("X-Api-Key"))
			}
			return nil
		})
		first := makeReq(t, "https://api.example.com/start", http.Header{"X-Api-Key": {"secret"}})
		target := makeReq(t, "https://trusted.example.com/dest", http.Header{"X-Api-Key": {"secret"}})

		if err := check(target, []*http.Request{first}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if !sawStripped {
			t.Fatal("custom callback saw unstripped X-Api-Key")
		}
		if got := target.Header.Get("X-Api-Key"); got != "secret" {
			t.Fatalf("restored X-Api-Key = %q, want \"secret\"", got)
		}
	})

	t.Run("custom callback returning nil still cannot follow https downgrade", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(func(*http.Request, []*http.Request) error {
			return nil
		})
		first := makeReq(t, "https://api.example.com/start", nil)
		target := makeReq(t, "http://api.example.com/plain", nil)

		if err := check(target, []*http.Request{first}); !errors.Is(err, ErrHTTPSDowngrade) {
			t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
		}
	})

	t.Run("custom callback returning ErrUseLastResponse wins over downgrade error", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		})
		first := makeReq(t, "https://api.example.com/start", nil)
		target := makeReq(t, "http://api.example.com/plain", nil)

		if err := check(target, []*http.Request{first}); !errors.Is(err, http.ErrUseLastResponse) {
			t.Fatalf("err = %v, want http.ErrUseLastResponse", err)
		}
	})

	t.Run("nil callback enforces default 10-redirect cap", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(nil)
		first := makeReq(t, "https://api.example.com/0", nil)
		via := make([]*http.Request, 9, 10)
		for i := range via {
			via[i] = first
		}
		if err := check(makeReq(t, "https://api.example.com/9", nil), via); err != nil {
			t.Fatalf("9th redirect unexpectedly failed: %v", err)
		}
		via = append(via, first)
		if err := check(makeReq(t, "https://api.example.com/10", nil), via); err == nil {
			t.Fatal("10th redirect unexpectedly succeeded")
		}
	})
}

func TestWrapClientCopiesWithoutMutating(t *testing.T) {
	t.Parallel()

	if WrapClient(nil) != nil {
		t.Fatal("WrapClient(nil) != nil")
	}

	orig := &http.Client{Timeout: 5 * time.Second}
	wrapped := WrapClient(orig)

	if wrapped == orig {
		t.Fatal("WrapClient returned the same *http.Client pointer")
	}
	if orig.CheckRedirect != nil {
		t.Fatal("WrapClient mutated caller's CheckRedirect")
	}
	if wrapped.CheckRedirect == nil {
		t.Fatal("WrapClient left wrapped CheckRedirect nil")
	}
	if wrapped.Timeout != orig.Timeout {
		t.Fatalf("wrapped.Timeout = %v, want %v", wrapped.Timeout, orig.Timeout)
	}
}

func TestLeftOriginEdgeCases(t *testing.T) {
	t.Parallel()

	req := makeReq(t, "https://api.example.com/dest", nil)

	cases := []struct {
		name string
		req  *http.Request
		via  []*http.Request
		want bool
	}{
		{
			name: "empty via fails closed",
			req:  req,
			via:  nil,
			want: true,
		},
		{
			name: "nil via[0] fails closed",
			req:  req,
			via:  []*http.Request{nil},
			want: true,
		},
		{
			name: "nil req fails closed",
			req:  nil,
			via:  []*http.Request{req},
			want: true,
		},
		{
			name: "nil intermediate hop fails closed",
			req:  req,
			via:  []*http.Request{req, nil},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := leftOrigin(tc.req, tc.via); got != tc.want {
				t.Fatalf("leftOrigin = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWrapCheckRedirectHostOverride(t *testing.T) {
	t.Parallel()

	t.Run("scheme-relative cross-origin clears req.Host and strips headers before custom callback", func(t *testing.T) {
		t.Parallel()
		var sawEmptyHost, sawStripped bool
		check := WrapCheckRedirect(func(req *http.Request, via []*http.Request) error {
			sawEmptyHost = req.Host == ""
			sawStripped = req.Header.Get("Authorization") == "" && req.Header.Get("X-Api-Key") == ""
			return nil
		})

		first := makeReq(t, "https://lb.internal/start", fullTestHeaders())
		first.Host = "secret-api.example.com"

		// Simulate net/http preserving req.Host on a scheme-relative redirect
		// (Location: //attacker.example.com/steal).
		next := makeReq(t, "https://attacker.example.com/steal", fullTestHeaders())
		next.Host = "secret-api.example.com"

		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if !sawEmptyHost {
			t.Fatal("custom callback saw non-empty req.Host on cross-origin redirect")
		}
		if !sawStripped {
			t.Fatal("custom callback saw unstripped credentials on cross-origin redirect")
		}
		if next.Host != "" {
			t.Fatalf("next.Host = %q, want empty", next.Host)
		}
		if got := next.Header.Get("Accept"); got != "value" {
			t.Fatalf("Accept = %q, want \"value\"", got)
		}
	})

	t.Run("custom callback can explicitly restore req.Host for trusted target", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(func(req *http.Request, via []*http.Request) error {
			if req.URL.Hostname() == "lb-backup.internal" {
				req.Host = via[0].Host
			}
			return nil
		})

		first := makeReq(t, "https://lb.internal/start", fullTestHeaders())
		first.Host = "secret-api.example.com"

		next := makeReq(t, "https://lb-backup.internal/dest", fullTestHeaders())
		next.Host = "secret-api.example.com"

		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if next.Host != "secret-api.example.com" {
			t.Fatalf("next.Host = %q, want \"secret-api.example.com\"", next.Host)
		}
	})

	t.Run("absolute redirect to same URL host shifts virtual host and strips credentials", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(nil)

		first := makeReq(t, "https://lb.internal/start", fullTestHeaders())
		first.Host = "tenant-a.example.com"

		// Simulate net/http clearing req.Host on an absolute Location pointing
		// to the same URL host (Location: https://lb.internal/dest).
		next := makeReq(t, "https://lb.internal/dest", fullTestHeaders())
		next.Host = ""

		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if next.Host != "" {
			t.Fatalf("next.Host = %q, want empty", next.Host)
		}
		for _, k := range []string{"Authorization", "X-Api-Key", "Cookie", "Referer", "X-Custom-Header"} {
			if v := next.Header.Get(k); v != "" {
				t.Errorf("virtual-host shift preserved %s = %q", k, v)
			}
		}
		if got := next.Header.Get("Accept"); got != "value" {
			t.Errorf("Accept = %q, want \"value\"", got)
		}
	})

	t.Run("relative same-origin redirect preserves req.Host and credentials", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(nil)

		first := makeReq(t, "https://lb.internal/start", fullTestHeaders())
		first.Host = "tenant-a.example.com"

		next := makeReq(t, "https://lb.internal/next", fullTestHeaders())
		next.Host = "tenant-a.example.com"

		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if next.Host != "tenant-a.example.com" {
			t.Fatalf("next.Host = %q, want \"tenant-a.example.com\"", next.Host)
		}
		for _, k := range []string{"Authorization", "X-Api-Key", "Cookie", "X-Custom-Header", "Accept"} {
			if v := next.Header.Get(k); v == "" {
				t.Errorf("same-origin relative redirect dropped %s", k)
			}
		}
	})

	t.Run("host authority normalization handles case, default ports, and IPv6", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name      string
			firstURL  string
			firstHost string
			nextURL   string
			nextHost  string
			wantLeft  bool
		}{
			{
				name:      "normal request with empty redirect Host stays same origin",
				firstURL:  "https://api.example.com:443/a",
				firstHost: "api.example.com:443",
				nextURL:   "https://API.EXAMPLE.COM/b",
				nextHost:  "",
				wantLeft:  false,
			},
			{
				name:      "virtual host case and default port normalized",
				firstURL:  "https://lb.internal/a",
				firstHost: "TENANT.EXAMPLE.COM:443",
				nextURL:   "https://lb.internal/b",
				nextHost:  "tenant.example.com",
				wantLeft:  false,
			},
			{
				name:      "ipv6 virtual host default port normalized",
				firstURL:  "https://lb.internal/a",
				firstHost: "[::1]:443",
				nextURL:   "https://lb.internal/b",
				nextHost:  "[::1]",
				wantLeft:  false,
			},
			{
				name:      "ipv6 URL with empty redirect Host stays same origin",
				firstURL:  "https://[::1]/a",
				firstHost: "[::1]:443",
				nextURL:   "https://[::1]:443/b",
				nextHost:  "",
				wantLeft:  false,
			},
			{
				name:      "ipv6 virtual host port mismatch leaves origin",
				firstURL:  "https://lb.internal/a",
				firstHost: "[::1]:8443",
				nextURL:   "https://lb.internal/b",
				nextHost:  "[::1]",
				wantLeft:  true,
			},
			{
				name:      "virtual host trailing dot mismatch leaves origin",
				firstURL:  "https://lb.internal/a",
				firstHost: "tenant.example.com",
				nextURL:   "https://lb.internal/b",
				nextHost:  "tenant.example.com.",
				wantLeft:  true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				first := makeReq(t, tc.firstURL, nil)
				first.Host = tc.firstHost
				next := makeReq(t, tc.nextURL, nil)
				next.Host = tc.nextHost

				if got := leftOrigin(next, []*http.Request{first}); got != tc.wantLeft {
					t.Fatalf("leftOrigin = %v, want %v", got, tc.wantLeft)
				}
			})
		}
	})

	t.Run("virtual host shift and return stays foreign", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(nil)

		hop0 := makeReq(t, "https://lb.internal/a", fullTestHeaders())
		hop0.Host = "tenant-a.example.com"

		hop1 := makeReq(t, "https://lb.internal/b", nil)
		hop1.Host = ""

		hop2 := makeReq(t, "https://lb.internal/c", fullTestHeaders())
		hop2.Host = "tenant-a.example.com"

		if err := check(hop2, []*http.Request{hop0, hop1}); err != nil {
			t.Fatalf("check: %v", err)
		}
		if hop2.Host != "" {
			t.Fatalf("hop2.Host = %q, want empty after virtual-host bounce", hop2.Host)
		}
		if v := hop2.Header.Get("Authorization"); v != "" {
			t.Fatalf("hop2 preserved Authorization = %q after virtual-host bounce", v)
		}
	})
}
