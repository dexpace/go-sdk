// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package transport_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dexpace/go-sdk/transport"
)

func TestWithMaxRedirectsZeroDoesNotFollow(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/dest", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	tr := transport.New(transport.WithMaxRedirects(0))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/start", nil)
	resp, err := tr.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 (redirect not followed)", resp.StatusCode)
	}
}

func TestWithMaxRedirectsCaps(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	tr := transport.New(transport.WithMaxRedirects(2))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/start", nil)
	resp, err := tr.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected error after exceeding redirect cap")
	}
}

func TestWithRedirectPolicyCustom(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/dest", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)

	var hops int
	tr := transport.New(transport.WithRedirectPolicy(func(req *http.Request, via []*http.Request) error {
		hops = len(via)
		return nil // follow
	}))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/start", nil)
	resp, err := tr.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("status = %d, want 418 (redirect followed)", resp.StatusCode)
	}
	if hops != 1 {
		t.Fatalf("custom policy saw %d prior requests, want 1", hops)
	}
}

func TestWithClientBypassesRedirectOptions(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/dest", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)

	// A supplied client follows redirects by default. WithMaxRedirects(0) would
	// otherwise stop following, but WithClient takes precedence and the option
	// is ignored.
	tr := transport.New(
		transport.WithClient(&http.Client{}),
		transport.WithMaxRedirects(0),
	)
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/start", nil)
	resp, err := tr.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusTeapot {
		t.Fatalf("status = %d, want 418 (supplied client followed the redirect despite WithMaxRedirects(0))", resp.StatusCode)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSameOriginRedirectKeepsHeaders(t *testing.T) {
	t.Parallel()

	var got http.Header
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/dest", http.StatusFound)
			return
		}
		got = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	tr := transport.New(transport.WithRoundTripper(srv.Client().Transport))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/start", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-Api-Key", "api-secret")
	req.Header.Set("Cookie", "sid=secret")
	req.Header.Set("X-Custom", "keep-me")
	req.Header.Set("Accept", "application/json")

	resp, err := tr.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	for k, want := range map[string]string{
		"Authorization": "Bearer secret",
		"X-Api-Key":     "api-secret",
		"Cookie":        "sid=secret",
		"X-Custom":      "keep-me",
		"Accept":        "application/json",
	} {
		if v := got.Get(k); v != want {
			t.Errorf("same-origin %s = %q, want %q", k, v, want)
		}
	}
}

func TestSubdomainRedirectStripsCredentialsAndKeepsMessageHeaders(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		method         string
		body           string
		redirectStatus int
		wantHeaders    map[string]string
	}{
		{
			name:           "302 GET keeps Accept and User-Agent",
			method:         http.MethodGet,
			redirectStatus: http.StatusFound,
			wantHeaders: map[string]string{
				"Accept":     "application/json",
				"User-Agent": "dexpace-test/1.0",
			},
		},
		{
			name:           "307 POST keeps Content-Type, Accept, and User-Agent",
			method:         http.MethodPost,
			body:           `{"ok":true}`,
			redirectStatus: http.StatusTemporaryRedirect,
			wantHeaders: map[string]string{
				"Accept":       "application/json",
				"Content-Type": "application/json",
				"User-Agent":   "dexpace-test/1.0",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got http.Header
			rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() == "api.example.com" {
					return &http.Response{
						StatusCode: tc.redirectStatus,
						Header:     http.Header{"Location": {"https://sub.api.example.com/dest"}},
						Body:       http.NoBody,
						Request:    r,
					}, nil
				}
				got = r.Header.Clone()
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
			})

			tr := transport.New(transport.WithRoundTripper(rt))
			var bodyReader *strings.Reader
			var req *http.Request
			if tc.body != "" {
				bodyReader = strings.NewReader(tc.body)
				req, _ = http.NewRequest(tc.method, "https://api.example.com/start?api_key=secret", bodyReader)
			} else {
				req, _ = http.NewRequest(tc.method, "https://api.example.com/start?api_key=secret", nil)
			}
			req.Header.Set("Authorization", "Bearer secret")
			req.Header.Set("X-Api-Key", "api-secret")
			req.Header.Set("Cookie", "sid=secret")
			req.Header.Set("X-Custom", "drop-me")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "dexpace-test/1.0")

			resp, err := tr.Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			t.Cleanup(func() { _ = resp.Body.Close() })

			for _, dropped := range []string{"Authorization", "X-Api-Key", "Cookie", "X-Custom", "Referer"} {
				if v := got.Get(dropped); v != "" {
					t.Errorf("subdomain redirect forwarded %s = %q", dropped, v)
				}
			}
			for k, want := range tc.wantHeaders {
				if v := got.Get(k); v != want {
					t.Errorf("subdomain redirect %s = %q, want %q", k, v, want)
				}
			}
		})
	}
}

func TestRedirectHopBackToOriginDropsCredentials(t *testing.T) {
	t.Parallel()

	var (
		finalHdr http.Header
		serverA  *httptest.Server
		serverB  *httptest.Server
	)
	serverA = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, serverB.URL+"/bounce", http.StatusFound)
			return
		}
		finalHdr = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(serverA.Close)

	serverB = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, serverA.URL+"/return", http.StatusFound)
	}))
	t.Cleanup(serverB.Close)

	tr := transport.New(transport.WithRoundTripper(serverA.Client().Transport))
	req, _ := http.NewRequest(http.MethodGet, serverA.URL+"/start?api_key=secret", nil)
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("X-Api-Key", "api-secret")
	req.Header.Set("Cookie", "sid=secret")
	req.Header.Set("X-Custom", "private")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "dexpace-test/1.0")

	resp, err := tr.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	for _, dropped := range []string{"Authorization", "X-Api-Key", "Cookie", "X-Custom", "Referer"} {
		if v := finalHdr.Get(dropped); v != "" {
			t.Errorf("A->B->A redirect forwarded %s = %q", dropped, v)
		}
	}
	if got := finalHdr.Get("Accept"); got != "application/json" {
		t.Errorf("A->B->A Accept = %q, want \"application/json\"", got)
	}
	if got := finalHdr.Get("User-Agent"); got != "dexpace-test/1.0" {
		t.Errorf("A->B->A User-Agent = %q, want \"dexpace-test/1.0\"", got)
	}
}

func TestHTTPSDowngradeChains(t *testing.T) {
	t.Parallel()

	t.Run("https to http refused without dialing plaintext", func(t *testing.T) {
		t.Parallel()
		var plainHits atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plainHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(plain.Close)

		api := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/?token=supersecret", http.StatusFound))
		t.Cleanup(api.Close)

		tr := transport.New(transport.WithRoundTripper(api.Client().Transport))
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		resp, err := tr.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected error refusing https -> http redirect")
		}
		if plainHits.Load() != 0 {
			t.Fatalf("plaintext server received %d requests, want 0", plainHits.Load())
		}
		var ue *url.Error
		if errors.As(err, &ue) && strings.Contains(ue.Err.Error(), "supersecret") {
			t.Fatalf("underlying redirect error leaked query secret: %q", ue.Err.Error())
		}
	})

	t.Run("https to https to http refused", func(t *testing.T) {
		t.Parallel()
		var plainHits atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plainHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(plain.Close)

		mid := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/plain", http.StatusFound))
		t.Cleanup(mid.Close)

		api := httptest.NewTLSServer(http.RedirectHandler(mid.URL+"/mid", http.StatusFound))
		t.Cleanup(api.Close)

		tr := transport.New(transport.WithRoundTripper(api.Client().Transport))
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		resp, err := tr.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected error refusing https -> https -> http redirect")
		}
		if plainHits.Load() != 0 {
			t.Fatalf("plaintext server received %d requests, want 0", plainHits.Load())
		}
	})

	t.Run("http to https to http refused", func(t *testing.T) {
		t.Parallel()
		var plainHits atomic.Int32
		plainEnd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plainHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(plainEnd.Close)

		mid := httptest.NewTLSServer(http.RedirectHandler(plainEnd.URL+"/plain", http.StatusFound))
		t.Cleanup(mid.Close)

		start := httptest.NewServer(http.RedirectHandler(mid.URL+"/mid", http.StatusFound))
		t.Cleanup(start.Close)

		tr := transport.New(transport.WithRoundTripper(mid.Client().Transport))
		req, _ := http.NewRequest(http.MethodGet, start.URL+"/start", nil)
		resp, err := tr.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected error refusing http -> https -> http redirect")
		}
		if plainHits.Load() != 0 {
			t.Fatalf("plaintext endpoint received %d requests, want 0", plainHits.Load())
		}
	})

	t.Run("http to http cross-origin allowed with headers stripped", func(t *testing.T) {
		t.Parallel()
		var got http.Header
		dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(dest.Close)

		start := httptest.NewServer(http.RedirectHandler(dest.URL+"/dest", http.StatusFound))
		t.Cleanup(start.Close)

		tr := transport.New()
		req, _ := http.NewRequest(http.MethodGet, start.URL+"/start", nil)
		req.Header.Set("X-Api-Key", "secret")
		req.Header.Set("Accept", "application/json")
		resp, err := tr.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if v := got.Get("X-Api-Key"); v != "" {
			t.Errorf("http -> http cross-origin forwarded X-Api-Key = %q", v)
		}
		if v := got.Get("Accept"); v != "application/json" {
			t.Errorf("http -> http cross-origin Accept = %q, want \"application/json\"", v)
		}
	})

	t.Run("http to https allowed with headers stripped", func(t *testing.T) {
		t.Parallel()
		var got http.Header
		dest := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(dest.Close)

		start := httptest.NewServer(http.RedirectHandler(dest.URL+"/dest", http.StatusFound))
		t.Cleanup(start.Close)

		tr := transport.New(transport.WithRoundTripper(dest.Client().Transport))
		req, _ := http.NewRequest(http.MethodGet, start.URL+"/start", nil)
		req.Header.Set("X-Api-Key", "secret")
		req.Header.Set("Accept", "application/json")
		resp, err := tr.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if v := got.Get("X-Api-Key"); v != "" {
			t.Errorf("http -> https forwarded X-Api-Key = %q", v)
		}
		if v := got.Get("Accept"); v != "application/json" {
			t.Errorf("http -> https Accept = %q, want \"application/json\"", v)
		}
	})
}

func TestWithMaxRedirectsZeroOnHTTPSDowngradeReturns302(t *testing.T) {
	t.Parallel()

	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(plain.Close)

	api := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/plain", http.StatusFound))
	t.Cleanup(api.Close)

	tr := transport.New(
		transport.WithRoundTripper(api.Client().Transport),
		transport.WithMaxRedirects(0),
	)
	req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
	resp, err := tr.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	if plainHits.Load() != 0 {
		t.Fatalf("plaintext server received %d requests, want 0", plainHits.Load())
	}
}

func TestWithRedirectPolicyRunsAfterStrippingAndCannotDowngrade(t *testing.T) {
	t.Parallel()

	t.Run("restores header for trusted HTTPS target", func(t *testing.T) {
		t.Parallel()
		var got http.Header
		trusted := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(trusted.Close)

		api := httptest.NewTLSServer(http.RedirectHandler(trusted.URL+"/dest", http.StatusFound))
		t.Cleanup(api.Close)

		var policySawStripped bool
		tr := transport.New(
			transport.WithRoundTripper(api.Client().Transport),
			transport.WithRedirectPolicy(func(req *http.Request, via []*http.Request) error {
				policySawStripped = req.Header.Get("X-Api-Key") == "" && req.Header.Get("Authorization") == ""
				req.Header.Set("X-Api-Key", via[0].Header.Get("X-Api-Key"))
				return nil
			}),
		)
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		req.Header.Set("X-Api-Key", "api-secret")
		req.Header.Set("Authorization", "Bearer secret")

		resp, err := tr.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if !policySawStripped {
			t.Fatal("WithRedirectPolicy ran before off-origin headers were stripped")
		}
		if v := got.Get("X-Api-Key"); v != "api-secret" {
			t.Errorf("restored X-Api-Key = %q, want \"api-secret\"", v)
		}
		if v := got.Get("Authorization"); v != "" {
			t.Errorf("unrestored Authorization leaked: %q", v)
		}
	})

	t.Run("cannot follow https to http even when returning nil", func(t *testing.T) {
		t.Parallel()
		var plainHits atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plainHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(plain.Close)

		api := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/plain", http.StatusFound))
		t.Cleanup(api.Close)

		tr := transport.New(
			transport.WithRoundTripper(api.Client().Transport),
			transport.WithRedirectPolicy(func(*http.Request, []*http.Request) error {
				return nil
			}),
		)
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		resp, err := tr.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected error refusing https -> http despite custom policy returning nil")
		}
		if plainHits.Load() != 0 {
			t.Fatalf("plaintext server received %d requests, want 0", plainHits.Load())
		}
	})
}

func TestWithClientDoesNotMutateCallerAndProtectsRedirects(t *testing.T) {
	t.Parallel()

	var got http.Header
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(other.Close)

	api := httptest.NewTLSServer(http.RedirectHandler(other.URL+"/dest", http.StatusFound))
	t.Cleanup(api.Close)

	callerClient := api.Client()
	if callerClient.CheckRedirect != nil {
		t.Fatal("precondition: expected caller CheckRedirect to be nil")
	}

	tr := transport.New(transport.WithClient(callerClient))
	if callerClient.CheckRedirect != nil {
		t.Fatal("transport.New(WithClient) mutated caller's *http.Client.CheckRedirect")
	}

	req, _ := http.NewRequest(http.MethodGet, api.URL+"/start?api_key=secret", nil)
	req.Header.Set("X-Api-Key", "api-secret")
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Accept", "application/json")

	resp, err := tr.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if v := got.Get("X-Api-Key"); v != "" {
		t.Errorf("WithClient redirect forwarded X-Api-Key = %q", v)
	}
	if v := got.Get("Authorization"); v != "" {
		t.Errorf("WithClient redirect forwarded Authorization = %q", v)
	}
	if v := got.Get("Referer"); v != "" {
		t.Errorf("WithClient redirect forwarded Referer = %q", v)
	}
	if v := got.Get("Accept"); v != "application/json" {
		t.Errorf("WithClient redirect Accept = %q, want \"application/json\"", v)
	}
}

func TestDefaultRedirectCapEnforced(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	tr := transport.New()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/loop", nil)
	resp, err := tr.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected error after default 10-redirect cap")
	}
	if got := hits.Load(); got != 10 {
		t.Fatalf("hits = %d, want 10", got)
	}
}
