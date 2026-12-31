// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package transport_test

import (
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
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

	for _, n := range []int{1, 2, 12} { // 12 is above net/http's default of 10
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			t.Parallel()

			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Redirect(w, r, "/next", http.StatusFound)
			}))
			t.Cleanup(srv.Close)

			req, _ := http.NewRequest(http.MethodGet, srv.URL+"/start", nil)
			resp, err := transport.New(transport.WithMaxRedirects(n)).Do(req)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatal("expected an error after exceeding the cap")
			}
			if got := int(requests.Load()); got != n {
				t.Errorf("requests = %d, want %d", got, n)
			}
		})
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

			var (
				got              http.Header
				gotContentLength int64
			)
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
				gotContentLength = r.ContentLength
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
			req.Header.Set("Content-Length", "999")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "dexpace-test/1.0")

			resp, err := tr.Do(req)
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			t.Cleanup(func() { _ = resp.Body.Close() })

			for _, dropped := range []string{"Authorization", "X-Api-Key", "Cookie", "X-Custom", "Referer", "Content-Length"} {
				if v := got.Get(dropped); v != "" {
					t.Errorf("subdomain redirect forwarded %s = %q", dropped, v)
				}
			}
			for k, want := range tc.wantHeaders {
				if v := got.Get(k); v != want {
					t.Errorf("subdomain redirect %s = %q, want %q", k, v, want)
				}
			}
			if tc.body != "" && gotContentLength != int64(len(tc.body)) {
				t.Errorf("subdomain 307 redirect req.ContentLength = %d, want %d", gotContentLength, len(tc.body))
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

	cases := []struct {
		chain   []string // the scheme of each server, every one on its own port
		refused bool
	}{
		{[]string{"https", "http"}, true},
		{[]string{"https", "https", "http"}, true},
		{[]string{"http", "https", "http"}, true},
		{[]string{"http", "http"}, false},
		{[]string{"http", "https"}, false},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.chain, " to "), func(t *testing.T) {
			t.Parallel()

			received := make(chan http.Header, 1)
			var next http.Handler = http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				received <- r.Header.Clone()
			})
			// Trusts the certificate that every httptest TLS server uses.
			trusted := httptest.NewTLSServer(nil)
			t.Cleanup(trusted.Close)
			var start string
			for _, scheme := range slices.Backward(tc.chain) {
				serve := httptest.NewServer
				if scheme == "https" {
					serve = httptest.NewTLSServer
				}
				srv := serve(next)
				t.Cleanup(srv.Close)
				start, next = srv.URL, http.RedirectHandler(srv.URL+"/next", http.StatusFound)
			}

			req, _ := http.NewRequest(http.MethodGet, start, nil)
			req.Header.Set("X-Api-Key", "secret")
			req.Header.Set("Accept", "application/json")
			resp, err := transport.New(transport.WithRoundTripper(trusted.Client().Transport)).Do(req)
			if tc.refused {
				if !errors.Is(err, transport.ErrHTTPSDowngrade) {
					t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
				}
				if len(received) != 0 {
					t.Fatal("the plaintext server was contacted")
				}
				return
			}
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			t.Cleanup(func() { _ = resp.Body.Close() })
			if len(received) != 1 {
				t.Fatal("the last server was never reached")
			}
			got := <-received
			if v := got.Get("X-Api-Key"); v != "" {
				t.Errorf("X-Api-Key = %q, want it dropped", v)
			}
			if v := got.Get("Accept"); v != "application/json" {
				t.Errorf("Accept = %q, want it kept", v)
			}
		})
	}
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
		_, err := tr.Do(req)
		if !errors.Is(err, transport.ErrHTTPSDowngrade) {
			t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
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

func TestHostOverrideRedirects(t *testing.T) {
	t.Parallel()

	t.Run("scheme-relative redirect clears Host and prevents jar cookie leak", func(t *testing.T) {
		t.Parallel()

		var (
			attackerHost string
			attackerHdr  http.Header
		)
		attacker := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attackerHost = r.Host
			attackerHdr = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(attacker.Close)

		attackerURL, err := url.Parse(attacker.URL)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", attacker.URL, err)
		}

		var (
			originHost   string
			originCookie string
		)
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			originHost = r.Host
			originCookie = r.Header.Get("Cookie")
			// Scheme-relative Location: net/http considers !url.Parse(loc).IsAbs()
			// and would otherwise preserve req.Host onto attacker.
			w.Header().Set("Location", "//"+attackerURL.Host+"/steal")
			w.WriteHeader(http.StatusFound)
		}))
		t.Cleanup(api.Close)

		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatalf("cookiejar.New: %v", err)
		}
		vhostURL, err := url.Parse("https://secret-api.example.com/")
		if err != nil {
			t.Fatalf("url.Parse: %v", err)
		}
		jar.SetCookies(vhostURL, []*http.Cookie{{
			Name:     "session",
			Value:    "vhost-secret",
			Secure:   true,
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		}})

		callerClient := api.Client()
		callerClient.Jar = jar
		tr := transport.New(transport.WithClient(callerClient))

		req, err := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		if err != nil {
			t.Fatalf("http.NewRequest: %v", err)
		}
		req.Host = "secret-api.example.com"
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("X-Api-Key", "api-secret")
		req.Header.Set("X-Custom", "private")
		req.Header.Set("Accept", "application/json")

		resp, err := tr.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if originHost != "secret-api.example.com" {
			t.Fatalf("precondition: origin Host = %q, want \"secret-api.example.com\"", originHost)
		}
		if originCookie != "session=vhost-secret" {
			t.Fatalf("precondition: origin Cookie = %q, want \"session=vhost-secret\"", originCookie)
		}
		if attackerHost != attackerURL.Host {
			t.Errorf("attacker Host = %q, want %q (custom Host leaked)", attackerHost, attackerURL.Host)
		}
		for _, dropped := range []string{"Cookie", "Authorization", "X-Api-Key", "X-Custom", "Referer"} {
			if v := attackerHdr.Get(dropped); v != "" {
				t.Errorf("scheme-relative redirect leaked %s = %q to attacker", dropped, v)
			}
		}
		if got := attackerHdr.Get("Accept"); got != "application/json" {
			t.Errorf("attacker Accept = %q, want \"application/json\"", got)
		}
	})

	t.Run("absolute redirect to same URL host drops credentials on virtual-host shift", func(t *testing.T) {
		t.Parallel()

		var (
			destHost string
			destHdr  http.Header
			api      *httptest.Server
		)
		api = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				// Absolute redirect to the same URL host clears req.Host in net/http,
				// shifting the virtual host from tenant-a.example.com to api's host.
				w.Header().Set("Location", api.URL+"/dest")
				w.WriteHeader(http.StatusFound)
				return
			}
			destHost = r.Host
			destHdr = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(api.Close)

		apiURL, err := url.Parse(api.URL)
		if err != nil {
			t.Fatalf("url.Parse(%q): %v", api.URL, err)
		}

		tr := transport.New(transport.WithRoundTripper(api.Client().Transport))
		req, err := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		if err != nil {
			t.Fatalf("http.NewRequest: %v", err)
		}
		req.Host = "tenant-a.example.com"
		req.Header.Set("Authorization", "Bearer secret")
		req.Header.Set("X-Api-Key", "api-secret")
		req.Header.Set("Cookie", "sid=secret")
		req.Header.Set("X-Custom", "private")
		req.Header.Set("Accept", "application/json")

		resp, err := tr.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if destHost != apiURL.Host {
			t.Fatalf("dest Host = %q, want %q", destHost, apiURL.Host)
		}
		for _, dropped := range []string{"Authorization", "X-Api-Key", "Cookie", "X-Custom", "Referer"} {
			if v := destHdr.Get(dropped); v != "" {
				t.Errorf("virtual-host shift forwarded %s = %q", dropped, v)
			}
		}
		if got := destHdr.Get("Accept"); got != "application/json" {
			t.Errorf("virtual-host shift Accept = %q, want \"application/json\"", got)
		}
	})

	t.Run("relative same-origin redirect preserves Host override and credentials", func(t *testing.T) {
		t.Parallel()

		var (
			nextHost string
			nextHdr  http.Header
		)
		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/start" {
				w.Header().Set("Location", "/next")
				w.WriteHeader(http.StatusFound)
				return
			}
			nextHost = r.Host
			nextHdr = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(api.Close)

		tr := transport.New(transport.WithRoundTripper(api.Client().Transport))
		req, err := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		if err != nil {
			t.Fatalf("http.NewRequest: %v", err)
		}
		req.Host = "tenant-a.example.com"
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

		if nextHost != "tenant-a.example.com" {
			t.Fatalf("same-origin relative redirect Host = %q, want \"tenant-a.example.com\"", nextHost)
		}
		for k, want := range map[string]string{
			"Authorization": "Bearer secret",
			"X-Api-Key":     "api-secret",
			"Cookie":        "sid=secret",
			"X-Custom":      "keep-me",
			"Accept":        "application/json",
		} {
			if v := nextHdr.Get(k); v != want {
				t.Errorf("same-origin relative redirect %s = %q, want %q", k, v, want)
			}
		}
	})
}
