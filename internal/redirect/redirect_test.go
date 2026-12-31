// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package redirect

import (
	"errors"
	"net/http"
	"net/url"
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

func fullTestHeaders() http.Header {
	h := http.Header{
		"Accept":              {"application/json"},
		"Accept-Encoding":     {"gzip"},
		"Accept-Language":     {"en-US"},
		"Cache-Control":       {"no-cache"},
		"Content-Encoding":    {"gzip"},
		"Content-Language":    {"en"},
		"Content-Length":      {"42"},
		"Content-Type":        {"application/json"},
		"Range":               {"bytes=0-99"},
		"User-Agent":          {"dexpace-go-sdk/test"},
		"Authorization":       {"Bearer secret"},
		"Proxy-Authorization": {"Basic secret"},
		"Cookie":              {"sid=secret"},
		"Referer":             {"https://api.example.com/?api_key=secret"},
		"X-Api-Key":           {"secret"},
		"Idempotency-Key":     {"idem-123"},
		"Traceparent":         {"00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
		"Date":                {"Wed, 21 Oct 2015 07:28:00 GMT"},
		"X-Custom-Header":     {"private"},
	}
	// Include non-canonical keys directly in the map to verify canonicalization.
	raw := map[string][]string(h)
	raw["x-lower-secret"] = []string{"leaked"}
	raw["accept"] = []string{"text/plain"}
	return h
}

func TestWrapCheckRedirectHeaderFiltering(t *testing.T) {
	t.Parallel()

	allowed := []string{
		"Accept",
		"Accept-Encoding",
		"Accept-Language",
		"Cache-Control",
		"Content-Encoding",
		"Content-Language",
		"Content-Length",
		"Content-Type",
		"Range",
		"User-Agent",
	}
	stripped := []string{
		"Authorization",
		"Proxy-Authorization",
		"Cookie",
		"Referer",
		"X-Api-Key",
		"Idempotency-Key",
		"Traceparent",
		"Date",
		"X-Custom-Header",
		"x-lower-secret",
	}

	t.Run("same origin keeps all headers", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(nil)
		first := makeReq(t, "https://api.example.com:443/start", fullTestHeaders())
		next := makeReq(t, "https://API.EXAMPLE.COM/dest", fullTestHeaders())

		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatalf("check: %v", err)
		}
		for _, k := range append(append([]string{}, allowed...), stripped...) {
			if len(next.Header[k]) == 0 {
				t.Errorf("same-origin redirect dropped header %q", k)
			}
		}
	})

	t.Run("off origin keeps only message headers", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(nil)
		first := makeReq(t, "https://api.example.com/start", fullTestHeaders())
		next := makeReq(t, "https://sub.api.example.com/dest", fullTestHeaders())

		if err := check(next, []*http.Request{first}); err != nil {
			t.Fatalf("check: %v", err)
		}
		for _, k := range allowed {
			if len(next.Header[k]) == 0 {
				t.Errorf("off-origin redirect dropped allowed header %q", k)
			}
		}
		rawNext := map[string][]string(next.Header)
		if len(rawNext["accept"]) == 0 {
			t.Error("off-origin redirect dropped non-canonical allowed header \"accept\"")
		}
		for _, k := range stripped {
			if len(next.Header[k]) != 0 {
				t.Errorf("off-origin redirect preserved disallowed header %q = %v", k, next.Header[k])
			}
		}
	})

	t.Run("hop back to initial origin after leaving stays foreign", func(t *testing.T) {
		t.Parallel()
		check := WrapCheckRedirect(nil)
		hop0 := makeReq(t, "https://api.example.com/a", fullTestHeaders())
		hop1 := makeReq(t, "https://other.example.com/b", nil)
		hop2 := makeReq(t, "https://api.example.com/c", fullTestHeaders())

		if err := check(hop2, []*http.Request{hop0, hop1}); err != nil {
			t.Fatalf("check: %v", err)
		}
		for _, k := range allowed {
			if len(hop2.Header[k]) == 0 {
				t.Errorf("A->B->A redirect dropped allowed header %q", k)
			}
		}
		for _, k := range stripped {
			if len(hop2.Header[k]) != 0 {
				t.Errorf("A->B->A redirect preserved disallowed header %q = %v", k, hop2.Header[k])
			}
		}
	})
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
