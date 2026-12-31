// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package dexpace_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dexpace "github.com/dexpace/go-sdk"
	"github.com/dexpace/go-sdk/auth"
	"github.com/dexpace/go-sdk/conditions"
	"github.com/dexpace/go-sdk/httperr"
	"github.com/dexpace/go-sdk/pipeline"
	"github.com/dexpace/go-sdk/retry"
	"github.com/dexpace/go-sdk/sse"
	"github.com/dexpace/go-sdk/transport"
)

func TestRedirectKeepsCredentialsOnOrigin(t *testing.T) {
	t.Parallel()

	targets := []struct {
		name    string
		serve   func(http.Handler) *httptest.Server
		host    string
		refused bool
	}{
		{"another port", httptest.NewTLSServer, "127.0.0.1", false},
		{"plaintext", httptest.NewServer, "127.0.0.1", true},
		{"plaintext on another host", httptest.NewServer, "localhost", true},
	}
	auths := []struct {
		name   string
		header string
		option dexpace.Option
	}{
		{"API key", "X-Api-Key", dexpace.WithAPIKey("X-Api-Key", "secret")},
		{"Bearer", "Authorization", dexpace.WithCredential(auth.StaticToken("secret"))},
		{"Basic", "Authorization", dexpace.WithBasicAuth("user", "secret")},
	}
	transports := []struct {
		name string
		wrap func(*http.Client) pipeline.Transporter
	}{
		{"transport.New", func(c *http.Client) pipeline.Transporter {
			return transport.New(transport.WithRoundTripper(c.Transport))
		}},
		{"raw client", func(c *http.Client) pipeline.Transporter { return c }},
	}

	for _, target := range targets {
		for _, a := range auths {
			for _, tr := range transports {
				t.Run(target.name+"/"+a.name+"/"+tr.name, func(t *testing.T) {
					t.Parallel()

					received := make(chan http.Header, 1)
					other := target.serve(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
						received <- r.Header.Clone()
					}))
					t.Cleanup(other.Close)
					location := strings.Replace(other.URL, "127.0.0.1", target.host, 1)
					api := httptest.NewTLSServer(http.RedirectHandler(location, http.StatusFound))
					t.Cleanup(api.Close)

					client := dexpace.New(a.option, dexpace.WithTransport(tr.wrap(api.Client())))
					req, err := http.NewRequest(http.MethodGet, api.URL+"/?api_key=secret", nil)
					if err != nil {
						t.Fatalf("new request: %v", err)
					}
					resp, err := client.Do(req)
					if target.refused {
						if !errors.Is(err, transport.ErrHTTPSDowngrade) {
							t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
						}
						if len(received) != 0 {
							t.Fatal("the target of a refused redirect was contacted")
						}
						return
					}
					if err != nil {
						t.Fatalf("Do: %v", err)
					}
					t.Cleanup(func() { _ = resp.Body.Close() })
					if len(received) != 1 {
						t.Fatal("the target was never reached")
					}
					got := <-received
					for _, k := range []string{a.header, "Referer"} {
						if v := got.Get(k); v != "" {
							t.Errorf("the target received %s: %s", k, v)
						}
					}
				})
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
		_, err := client.Do(req)
		if !errors.Is(err, transport.ErrHTTPSDowngrade) {
			t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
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

// crossOriginClient returns a client and the URL of an API that answers every
// request with a redirect of the given status to target, served on another port
// and so on another origin.
func crossOriginClient(t *testing.T, status int, target http.HandlerFunc) (*dexpace.Client, string) {
	t.Helper()

	storage := httptest.NewTLSServer(target)
	t.Cleanup(storage.Close)
	api := httptest.NewTLSServer(http.RedirectHandler(storage.URL+"/object", status))
	t.Cleanup(api.Close)

	client := dexpace.New(
		dexpace.WithTransport(api.Client()),
		dexpace.WithRetry(retry.Options{MaxRetries: 3, BaseDelay: 1, MaxDelay: 1}),
	)
	return client, api.URL
}

// The method, body and Range of a request follow a cross-origin redirect. A
// header that limits or qualifies them has to follow as well, or the target
// carries out a different request and reports success.
func TestCrossOriginRedirectKeepsRequestMeaning(t *testing.T) {
	t.Parallel()

	do := func(t *testing.T, client *dexpace.Client, req *http.Request) (*http.Response, string) {
		t.Helper()
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		return resp, string(body)
	}

	t.Run("If-Match still guards a write", func(t *testing.T) {
		t.Parallel()
		client, url := crossOriginClient(t, http.StatusTemporaryRedirect, func(w http.ResponseWriter, r *http.Request) {
			if v := r.Header.Get("If-Match"); v != "" && v != `"v2"` {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			w.WriteHeader(http.StatusNoContent) // the newer version is overwritten
		})
		req, _ := http.NewRequest(http.MethodPut, url, strings.NewReader("mine"))
		conditions.Conditions{IfMatch: []conditions.ETag{conditions.NewETag("v1")}}.Apply(req)
		if resp, _ := do(t, client, req); resp.StatusCode != http.StatusPreconditionFailed {
			t.Errorf("stale write: status = %d, want 412", resp.StatusCode)
		}
	})

	t.Run("If-Match of a finished write does not fail the GET that follows", func(t *testing.T) {
		t.Parallel()
		client, url := crossOriginClient(t, http.StatusSeeOther, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Etag", `"v2"`)
			http.ServeContent(w, r, "object", time.Time{}, strings.NewReader("stored"))
		})
		req, _ := http.NewRequest(http.MethodPut, url, strings.NewReader("mine"))
		conditions.Conditions{IfMatch: []conditions.ETag{conditions.NewETag("v1")}}.Apply(req)
		if resp, body := do(t, client, req); resp.StatusCode != http.StatusOK || body != "stored" {
			t.Errorf("GET after the write: %d %q, want 200 and the object", resp.StatusCode, body)
		}
	})

	t.Run("If-Range still guards a resumed download", func(t *testing.T) {
		t.Parallel()
		client, url := crossOriginClient(t, http.StatusFound, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Etag", `"v2"`)
			http.ServeContent(w, r, "object", time.Time{}, strings.NewReader("new content"))
		})
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		conditions.BytesFrom(4).Apply(req)
		req.Header.Set("If-Range", `"v1"`)
		if resp, body := do(t, client, req); resp.StatusCode != http.StatusOK || body != "new content" {
			t.Errorf("resume of a changed object: %d %q, want 200 and the whole object", resp.StatusCode, body)
		}
	})

	t.Run("Content-Range still marks a partial upload", func(t *testing.T) {
		t.Parallel()
		var got atomic.Value
		client, url := crossOriginClient(t, http.StatusTemporaryRedirect, func(_ http.ResponseWriter, r *http.Request) {
			got.Store(r.Header.Get("Content-Range"))
		})
		req, _ := http.NewRequest(http.MethodPut, url, strings.NewReader("XY"))
		req.Header.Set("Content-Range", "bytes 5-6/10")
		_, _ = do(t, client, req)
		if got.Load() != "bytes 5-6/10" {
			t.Errorf("Content-Range = %q: the part replaces the whole object", got.Load())
		}
	})

	t.Run("Idempotency-Key still covers a retried POST", func(t *testing.T) {
		t.Parallel()
		keys := make(chan string, 8)
		client, url := crossOriginClient(t, http.StatusTemporaryRedirect, func(w http.ResponseWriter, r *http.Request) {
			keys <- r.Header.Get("Idempotency-Key")
			if len(keys) == 1 {
				panic(http.ErrAbortHandler) // the write is applied, its answer is lost
			}
			w.WriteHeader(http.StatusCreated)
		})
		req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader("{}"))
		_, _ = do(t, client, req)
		close(keys)
		var sent []string
		for k := range keys {
			sent = append(sent, k)
		}
		if len(sent) != 2 || sent[0] == "" || sent[0] != sent[1] {
			t.Errorf("target saw keys %q, want one key sent twice", sent)
		}
	})

	t.Run("Last-Event-ID still resumes an event stream", func(t *testing.T) {
		t.Parallel()
		client, url := crossOriginClient(t, http.StatusTemporaryRedirect, func(w http.ResponseWriter, r *http.Request) {
			next := 1
			if id := r.Header.Get("Last-Event-ID"); id != "" {
				_, _ = fmt.Sscan(id, &next)
				next++
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "id: %d\ndata: %d\n\n", next, next)
		})
		req, _ := http.NewRequest(http.MethodGet, url, nil)
		var got []string
		for ev, err := range client.EventStream(t.Context(), req, sse.WithReconnectDelay(0)) {
			if err != nil {
				t.Fatalf("EventStream: %v", err)
			}
			if got = append(got, ev.Data); len(got) == 3 {
				break
			}
		}
		if want := []string{"1", "2", "3"}; !slices.Equal(got, want) {
			t.Errorf("events = %q, want %q", got, want)
		}
	})
}
