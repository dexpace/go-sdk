// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package pipeline_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dexpace/go-sdk/pipeline"
	"github.com/dexpace/go-sdk/transport"
)

// transporterFunc adapts a function to pipeline.Transporter.
type transporterFunc func(*http.Request) (*http.Response, error)

func (f transporterFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func okResponse(req *http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("ok")),
		Request:    req,
	}, nil
}

func TestPipelineRunsPoliciesInOrder(t *testing.T) {
	t.Parallel()

	var order []string
	mark := func(name string) pipeline.Policy {
		return pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
			order = append(order, name)
			return req.Next()
		})
	}

	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		order = append(order, "transport")
		return okResponse(req)
	})

	pl := pipeline.New(transport, mark("a"), mark("b"), mark("c"))

	req, err := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	want := []string{"a", "b", "c", "transport"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("policy order = %v, want %v", order, want)
	}
}

func TestPolicyCanShortCircuit(t *testing.T) {
	t.Parallel()

	reached := false
	gate := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		// Do not call Next: short-circuit the chain.
		return okResponse(req.Raw())
	})
	sentinel := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		reached = true
		return req.Next()
	})
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		reached = true
		return okResponse(req)
	})

	pl := pipeline.New(transport, gate, sentinel)
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if reached {
		t.Fatal("downstream policy/transport ran despite short-circuit")
	}
}

func TestNextCanBeCalledRepeatedly(t *testing.T) {
	t.Parallel()

	const attempts = 3
	calls := 0
	repeat := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		var resp *http.Response
		var err error
		for i := 0; i < attempts; i++ {
			resp, err = req.Next()
		}
		return resp, err
	})
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return okResponse(req)
	})

	pl := pipeline.New(transport, repeat)
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if calls != attempts {
		t.Fatalf("transport calls = %d, want %d", calls, attempts)
	}
}

func TestDoRejectsNilRequest(t *testing.T) {
	t.Parallel()

	pl := pipeline.New(transporterFunc(okResponse))
	if _, err := pl.Do(nil); err == nil {
		t.Fatal("expected error for nil request")
	}
}

func TestZeroPipelineDoFails(t *testing.T) {
	t.Parallel()

	var pl pipeline.Pipeline
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	if _, err := pl.Do(req); err == nil {
		t.Fatal("expected error from zero-value pipeline")
	}
}

func TestNewPanicsOnNilTransport(t *testing.T) {
	t.Parallel()

	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for nil transport")
		}
	}()
	_ = pipeline.New(nil)
}

func TestRewindBodyReplaysPayload(t *testing.T) {
	t.Parallel()

	var bodies []string
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		bodies = append(bodies, string(b))
		return okResponse(req)
	})

	replay := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		resp, err := req.Next()
		if err != nil {
			return nil, err
		}
		_ = resp.Body.Close()
		if err := req.RewindBody(); err != nil {
			return nil, err
		}
		return req.Next()
	})

	pl := pipeline.New(transport, replay)
	req, err := http.NewRequest(http.MethodPost, "https://example.test/", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if len(bodies) != 2 || bodies[0] != "payload" || bodies[1] != "payload" {
		t.Fatalf("bodies = %v, want both \"payload\"", bodies)
	}
}

func TestValuesPropagateDownstream(t *testing.T) {
	t.Parallel()

	type ctxKey struct{}
	producer := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		req.SetValue(ctxKey{}, "hello")
		return req.Next()
	})
	var got any
	consumer := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		got = req.Value(ctxKey{})
		return req.Next()
	})

	pl := pipeline.New(transporterFunc(okResponse), producer, consumer)
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if got != "hello" {
		t.Fatalf("downstream value = %v, want \"hello\"", got)
	}
}

func TestErrorsPropagate(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("boom")
	transport := transporterFunc(func(*http.Request) (*http.Response, error) {
		return nil, wantErr
	})
	pl := pipeline.New(transport)
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	if _, err := pl.Do(req); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

func TestPipelineNewProtectsRawHTTPClientWithoutMutating(t *testing.T) {
	t.Parallel()

	t.Run("strips credentials cross-origin and keeps caller client untouched", func(t *testing.T) {
		t.Parallel()
		var got http.Header
		other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(other.Close)

		api := httptest.NewTLSServer(http.RedirectHandler(other.URL+"/dest", http.StatusFound))
		t.Cleanup(api.Close)

		httpClient := api.Client()
		addAuth := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
			req.Raw().Header.Set("X-Api-Key", "secret")
			req.Raw().Header.Set("Authorization", "Bearer secret")
			return req.Next()
		})

		pl := pipeline.New(httpClient, addAuth)
		if httpClient.CheckRedirect != nil {
			t.Fatal("pipeline.New mutated caller's *http.Client.CheckRedirect")
		}

		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start?api_key=secret", nil)
		req.Header.Set("Accept", "application/json")
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if v := got.Get("X-Api-Key"); v != "" {
			t.Errorf("pipeline.New(*http.Client) forwarded X-Api-Key = %q", v)
		}
		if v := got.Get("Authorization"); v != "" {
			t.Errorf("pipeline.New(*http.Client) forwarded Authorization = %q", v)
		}
		if v := got.Get("Referer"); v != "" {
			t.Errorf("pipeline.New(*http.Client) forwarded Referer = %q", v)
		}
		if v := got.Get("Accept"); v != "application/json" {
			t.Errorf("pipeline.New(*http.Client) Accept = %q, want \"application/json\"", v)
		}
	})

	t.Run("refuses https to http downgrade on raw http.Client", func(t *testing.T) {
		t.Parallel()
		var plainHits atomic.Int32
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			plainHits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(plain.Close)

		api := httptest.NewTLSServer(http.RedirectHandler(plain.URL+"/plain", http.StatusFound))
		t.Cleanup(api.Close)

		pl := pipeline.New(api.Client())
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		_, err := pl.Do(req)
		if !errors.Is(err, transport.ErrHTTPSDowngrade) {
			t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
		}
		if plainHits.Load() != 0 {
			t.Fatalf("plaintext server received %d requests, want 0", plainHits.Load())
		}
	})

	t.Run("preserves caller CheckRedirect after stripping without mutating client", func(t *testing.T) {
		t.Parallel()
		var got http.Header
		trusted := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Clone()
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(trusted.Close)

		api := httptest.NewTLSServer(http.RedirectHandler(trusted.URL+"/dest", http.StatusFound))
		t.Cleanup(api.Close)

		var sawStripped bool
		customCheck := func(req *http.Request, via []*http.Request) error {
			sawStripped = req.Header.Get("X-Api-Key") == ""
			req.Header.Set("X-Api-Key", via[0].Header.Get("X-Api-Key"))
			return nil
		}
		httpClient := api.Client()
		httpClient.CheckRedirect = customCheck

		pl := pipeline.New(httpClient)
		req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
		req.Header.Set("X-Api-Key", "secret")
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if !sawStripped {
			t.Fatal("caller CheckRedirect ran before off-origin headers were stripped")
		}
		if v := got.Get("X-Api-Key"); v != "secret" {
			t.Fatalf("restored X-Api-Key = %q, want \"secret\"", v)
		}
	})
}

type timeoutNetErr struct{ msg string }

func (e timeoutNetErr) Error() string { return e.msg }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return false }

func TestPipelineRedactsTransportURLError(t *testing.T) {
	t.Parallel()

	sentinel := timeoutNetErr{msg: "i/o timeout"}

	cases := []struct {
		name string
		err  error
	}{
		{
			name: "direct *url.Error",
			err: &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
				Op:  "Get",
				URL: "https://alice:pw@api.example.test/v1/items?api_key=s3cret&page=2",
				Err: sentinel,
			},
		},
		{
			name: "wrapped *url.Error",
			err: fmt.Errorf("custom transport: %w", &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
				Op:  "Get",
				URL: "https://alice:pw@api.example.test/v1/items?api_key=s3cret&page=2",
				Err: sentinel,
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var seenByPolicy error
			observer := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
				resp, err := req.Next()
				seenByPolicy = err
				return resp, err
			})
			tr := transporterFunc(func(*http.Request) (*http.Response, error) {
				return nil, tc.err
			})

			pl := pipeline.New(tr, observer)
			req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/v1/items", nil)
			_, err := pl.Do(req)
			if err == nil {
				t.Fatal("expected error")
			}

			for _, label := range []struct {
				name string
				err  error
			}{
				{"policy", seenByPolicy},
				{"caller", err},
			} {
				for _, secret := range []string{"alice", "pw", "s3cret", "page=2"} {
					if strings.Contains(label.err.Error(), secret) {
						t.Errorf("%s error %q leaked %q", label.name, label.err.Error(), secret)
					}
				}
				var ue *url.Error
				if !errors.As(label.err, &ue) {
					t.Fatalf("%s: errors.As(*url.Error) failed", label.name)
				}
				if ue.Op != "Get" {
					t.Errorf("%s: ue.Op = %q, want Get", label.name, ue.Op)
				}
				if ue.URL != "https://api.example.test/v1/items?api_key=REDACTED&page=REDACTED" {
					t.Errorf("%s: ue.URL = %q, want redacted URL", label.name, ue.URL)
				}
				if !errors.Is(label.err, sentinel) {
					t.Errorf("%s: errors.Is lost sentinel cause", label.name)
				}
				var ne net.Error
				if !errors.As(label.err, &ne) || !ne.Timeout() {
					t.Errorf("%s: net.Error.Timeout() = false, want true", label.name)
				}
			}
		})
	}
}
