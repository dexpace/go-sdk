// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package dexpace_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	dexpace "github.com/dexpace/go-sdk"
	"github.com/dexpace/go-sdk/auth"
	"github.com/dexpace/go-sdk/httperr"
	"github.com/dexpace/go-sdk/pipeline"
	"github.com/dexpace/go-sdk/retry"
	"github.com/dexpace/go-sdk/transport"
)

func TestRedirectKeepsCredentialsOnOrigin(t *testing.T) {
	t.Parallel()

	var got http.Header
	record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.WriteHeader(http.StatusOK)
	})
	otherPort := httptest.NewTLSServer(record)
	t.Cleanup(otherPort.Close)
	plain := httptest.NewServer(record)
	t.Cleanup(plain.Close)

	targets := []struct {
		name string
		url  string
	}{
		{"another host", strings.Replace(plain.URL, "127.0.0.1", "localhost", 1)},
		{"another port", otherPort.URL},
		{"https to http", plain.URL},
	}
	auths := []struct {
		name   string
		header string
		option dexpace.Option
	}{
		{"X-Api-Key", "X-Api-Key", dexpace.WithAPIKey("X-Api-Key", "secret")},
		{"Bearer", "Authorization", dexpace.WithCredential(auth.StaticToken("secret"))},
		{"Basic", "Authorization", dexpace.WithBasicAuth("user", "secret")},
	}

	for _, target := range targets {
		api := httptest.NewTLSServer(http.RedirectHandler(target.url, http.StatusFound))
		t.Cleanup(api.Close)

		transports := []struct {
			name string
			tr   pipeline.Transporter
		}{
			{"transport.New", transport.New(transport.WithRoundTripper(api.Client().Transport))},
			{"raw *http.Client", api.Client()},
		}
		for _, tr := range transports {
			for _, a := range auths {
				got = nil
				req, err := http.NewRequest(http.MethodGet, api.URL+"/?api_key=secret", nil)
				if err != nil {
					t.Fatalf("new request: %v", err)
				}
				client := dexpace.New(
					a.option,
					dexpace.WithTransport(tr.tr),
					dexpace.WithRetry(retry.Options{MaxRetries: 3, BaseDelay: 1, MaxDelay: 1}),
				)
				resp, err := client.Do(req)
				if err != nil {
					if got != nil {
						t.Errorf("%s (%s, %s) returned error %v yet still reached target", target.name, tr.name, a.name, err)
					}
					continue // refusing the redirect is fine
				}
				_ = resp.Body.Close()
				if got == nil {
					t.Fatalf("%s (%s, %s) succeeded without reaching target", target.name, tr.name, a.name)
				}
				if v := got.Get(a.header); v != "" {
					t.Errorf("%s (%s, %s) received %s: %s", target.name, tr.name, a.name, a.header, v)
				}
				if v := got.Get("Referer"); strings.Contains(v, "secret") {
					t.Errorf("%s (%s, %s) received the query key in Referer: %s", target.name, tr.name, a.name, v)
				}
			}
		}
	}
}

type redirectRoundTripFunc func(*http.Request) (*http.Response, error)

func (f redirectRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestRedirectCrossHostHTTPSDropsCredentials(t *testing.T) {
	t.Parallel()

	auths := []struct {
		name   string
		header string
		option dexpace.Option
	}{
		{"X-Api-Key", "X-Api-Key", dexpace.WithAPIKey("X-Api-Key", "secret")},
		{"Bearer", "Authorization", dexpace.WithCredential(auth.StaticToken("secret"))},
		{"Basic", "Authorization", dexpace.WithBasicAuth("user", "secret")},
	}

	for _, a := range auths {
		t.Run(a.name, func(t *testing.T) {
			t.Parallel()

			for _, mode := range []string{"transport.New", "raw *http.Client"} {
				var got http.Header
				rt := redirectRoundTripFunc(func(r *http.Request) (*http.Response, error) {
					if r.URL.Hostname() == "api.example.com" {
						return &http.Response{
							StatusCode: http.StatusFound,
							Header:     http.Header{"Location": {"https://other.example.com/dest"}},
							Body:       http.NoBody,
							Request:    r,
						}, nil
					}
					got = r.Header.Clone()
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
				})

				var tr pipeline.Transporter
				if mode == "transport.New" {
					tr = transport.New(transport.WithRoundTripper(rt))
				} else {
					tr = &http.Client{Transport: rt}
				}

				client := dexpace.New(
					a.option,
					dexpace.WithTransport(tr),
					dexpace.WithRetry(retry.Options{MaxRetries: 3, BaseDelay: 1, MaxDelay: 1}),
				)
				req, err := http.NewRequest(http.MethodGet, "https://api.example.com/start?api_key=secret", nil)
				if err != nil {
					t.Fatalf("new request: %v", err)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatalf("%s: Do: %v", mode, err)
				}
				_ = resp.Body.Close()

				if got == nil {
					t.Fatalf("%s: cross-host HTTPS target was never reached", mode)
				}
				if v := got.Get(a.header); v != "" {
					t.Errorf("%s: cross-host HTTPS redirect leaked %s = %q", mode, a.header, v)
				}
				if v := got.Get("Referer"); v != "" {
					t.Errorf("%s: cross-host HTTPS redirect leaked Referer = %q", mode, v)
				}
			}
		})
	}
}

func TestClientDoesNotRetryRefusedRedirects(t *testing.T) {
	t.Parallel()

	t.Run("https to http downgrade attempted once and error redacts secrets", func(t *testing.T) {
		t.Parallel()
		var (
			apiHits   atomic.Int32
			plainHits atomic.Int32
		)
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plainHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(plain.Close)

		api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			apiHits.Add(1)
			http.Redirect(w, r, plain.URL+"/?leak=supersecret", http.StatusFound)
		}))
		t.Cleanup(api.Close)

		client := dexpace.New(
			dexpace.WithAPIKey("X-Api-Key", "secret"),
			dexpace.WithTransport(api.Client()),
			dexpace.WithRetry(retry.Options{MaxRetries: 3, BaseDelay: 1, MaxDelay: 1}),
			dexpace.WithErrors(),
		)
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start?api_key=originsecret", nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected error refusing https -> http redirect")
		}
		var te *httperr.TransportError
		if !errors.As(err, &te) {
			t.Fatalf("err = %T (%v), want *httperr.TransportError", err, err)
		}
		if strings.Contains(err.Error(), "supersecret") || strings.Contains(err.Error(), "originsecret") {
			t.Fatalf("TransportError leaked query secret: %q", err.Error())
		}
		if got := apiHits.Load(); got != 1 {
			t.Fatalf("api hits = %d, want 1", got)
		}
		if got := plainHits.Load(); got != 0 {
			t.Fatalf("plaintext hits = %d, want 0", got)
		}
	})

	t.Run("redirect loop hits server 10 times not 40", func(t *testing.T) {
		t.Parallel()
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Redirect(w, r, "/loop", http.StatusFound)
		}))
		t.Cleanup(srv.Close)

		client := dexpace.New(
			dexpace.WithTransport(srv.Client()),
			dexpace.WithRetry(retry.Options{MaxRetries: 3, BaseDelay: 1, MaxDelay: 1}),
		)
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/loop", nil)
		resp, err := client.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			t.Fatal("expected redirect loop error")
		}
		if got := hits.Load(); got != 10 {
			t.Fatalf("hits = %d, want 10", got)
		}
	})
}
