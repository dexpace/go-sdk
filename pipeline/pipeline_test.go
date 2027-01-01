// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package pipeline_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

type closeCountingBody struct {
	io.Reader
	closes atomic.Int32
}

func (b *closeCountingBody) Close() error {
	b.closes.Add(1)
	return nil
}

type uncomparableBody struct {
	r     io.Reader
	close func() error
}

func (b uncomparableBody) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b uncomparableBody) Close() error               { return b.close() }

type trailerWritingBody struct {
	r       *strings.Reader
	trailer http.Header
	wrote   bool
}

func (b *trailerWritingBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if errors.Is(err, io.EOF) && !b.wrote {
		b.wrote = true
		b.trailer.Set("X-Checksum", "sha256:abc123")
	}
	return n, err
}

func (b *trailerWritingBody) Close() error { return nil }

func TestDoLeavesCallerRequestUntouched(t *testing.T) {
	t.Parallel()

	t.Run("nil header does not panic and stays nil", func(t *testing.T) {
		t.Parallel()

		u, err := url.Parse("https://example.test/items")
		if err != nil {
			t.Fatalf("parse url: %v", err)
		}
		var sawHeader string
		mutator := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
			req.Raw().Header.Set("X-Added", "from-policy")
			return req.Next()
		})
		tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
			sawHeader = req.Header.Get("X-Added")
			return okResponse(req)
		})

		pl := pipeline.New(tr, mutator)
		req := &http.Request{Method: http.MethodGet, URL: u}
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if sawHeader != "from-policy" {
			t.Fatalf("transport saw X-Added = %q, want \"from-policy\"", sawHeader)
		}
		if req.Header != nil {
			t.Fatalf("caller req.Header = %v, want nil", req.Header)
		}
	})

	t.Run("header url userinfo host and transfer encoding stay isolated", func(t *testing.T) {
		t.Parallel()

		req, err := http.NewRequest(http.MethodPost, "https://example.test/v1?k=v", strings.NewReader("hi"))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.URL.User = url.UserPassword("alice", "orig")
		req.Header.Set("X-Orig", "orig")
		req.Host = "orig.test"
		req.TransferEncoding = []string{"chunked"}

		var policyUser *url.Userinfo
		mutator := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			raw := r.Raw()
			policyUser = raw.URL.User
			raw.Header["X-Orig"][0] = "corrupted"
			raw.Header.Set("X-Added", "1")
			raw.URL.Path = "/mutated"
			raw.URL.RawQuery = "other=2"
			raw.URL.User = url.UserPassword("evil", "nope")
			raw.Host = "evil.test"
			raw.TransferEncoding[0] = "gzip"
			return r.Next()
		})

		pl := pipeline.New(transporterFunc(okResponse), mutator)
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if policyUser == req.URL.User {
			t.Error("URL.User pointer was shared with downstream policy")
		}
		if got := req.Header.Get("X-Orig"); got != "orig" {
			t.Errorf("caller Header[X-Orig] = %q, want \"orig\"", got)
		}
		if got := req.Header.Get("X-Added"); got != "" {
			t.Errorf("caller Header gained X-Added = %q", got)
		}
		if req.URL.Path != "/v1" || req.URL.RawQuery != "k=v" {
			t.Errorf("caller URL path/query = %q?%q, want /v1?k=v", req.URL.Path, req.URL.RawQuery)
		}
		if pw, ok := req.URL.User.Password(); req.URL.User.Username() != "alice" || !ok || pw != "orig" {
			t.Errorf("caller URL.User = %v, want alice:orig", req.URL.User)
		}
		if req.Host != "orig.test" {
			t.Errorf("caller Host = %q, want \"orig.test\"", req.Host)
		}
		if !slices.Equal(req.TransferEncoding, []string{"chunked"}) {
			t.Errorf("caller TransferEncoding = %v, want [chunked]", req.TransferEncoding)
		}
	})

	t.Run("streaming trailers written during body read reach server", func(t *testing.T) {
		t.Parallel()

		var gotBody, gotTrailer string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			gotTrailer = r.Trailer.Get("X-Checksum")
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		addHeader := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			r.Raw().Header.Set("X-Policy", "1")
			return r.Next()
		})
		pl := pipeline.New(srv.Client(), addHeader)

		trailer := http.Header{"X-Checksum": nil}
		body := &trailerWritingBody{r: strings.NewReader("streamed-body"), trailer: trailer}
		req, err := http.NewRequest(http.MethodPost, srv.URL, body)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.ContentLength = -1
		req.Trailer = trailer

		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if gotBody != "streamed-body" {
			t.Errorf("server body = %q, want \"streamed-body\"", gotBody)
		}
		if gotTrailer != "sha256:abc123" {
			t.Errorf("server Trailer[X-Checksum] = %q, want \"sha256:abc123\"", gotTrailer)
		}
		if got := req.Header.Get("X-Policy"); got != "" {
			t.Errorf("caller Header gained X-Policy = %q", got)
		}
	})

	t.Run("values are isolated from downstream and across attempts", func(t *testing.T) {
		t.Parallel()

		type keyA struct{}
		type keyB struct{}

		var outerAfterA, outerAfterB any
		var attemptSeenA, attemptSeenB []any

		outer := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			r.SetValue(keyA{}, "outer")
			resp, err := r.Next()
			if err != nil {
				return resp, err
			}
			outerAfterA = r.Value(keyA{})
			outerAfterB = r.Value(keyB{})
			return r.Next()
		})
		inner := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			attemptSeenA = append(attemptSeenA, r.Value(keyA{}))
			attemptSeenB = append(attemptSeenB, r.Value(keyB{}))
			r.SetValue(keyA{}, "mutated-by-inner")
			r.SetValue(keyB{}, "leaked")
			return r.Next()
		})

		pl := pipeline.New(transporterFunc(okResponse), outer, inner)
		req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if outerAfterA != "outer" || outerAfterB != nil {
			t.Errorf("outer values after Next = (%v, %v), want (\"outer\", nil)", outerAfterA, outerAfterB)
		}
		if len(attemptSeenA) != 2 || attemptSeenA[0] != "outer" || attemptSeenA[1] != "outer" {
			t.Errorf("inner saw keyA = %v, want [outer outer]", attemptSeenA)
		}
		if len(attemptSeenB) != 2 || attemptSeenB[0] != nil || attemptSeenB[1] != nil {
			t.Errorf("inner saw keyB = %v, want [<nil> <nil>]", attemptSeenB)
		}
	})
}

func TestDoClosesRequestBodyOnEarlyFailure(t *testing.T) {
	t.Parallel()

	t.Run("zero-value pipeline closes body and unblocks pipe", func(t *testing.T) {
		t.Parallel()

		pr, pw := io.Pipe()
		done := make(chan struct{})
		go func() {
			_, _ = pw.Write([]byte("upload"))
			close(done)
		}()

		var pl pipeline.Pipeline
		req, _ := http.NewRequest(http.MethodPut, "https://example.test/", pr)
		if _, err := pl.Do(req); err == nil {
			t.Fatal("want error from zero-value pipeline")
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("pipe writer still blocked after zero-value Pipeline.Do")
		}
	})

	t.Run("policy error and short-circuit close body once", func(t *testing.T) {
		t.Parallel()

		cases := []struct {
			name    string
			policy  pipeline.Policy
			wantErr bool
		}{
			{
				name: "policy error",
				policy: pipeline.PolicyFunc(func(*pipeline.Request) (*http.Response, error) {
					return nil, errors.New("rejected")
				}),
				wantErr: true,
			},
			{
				name: "policy short-circuit",
				policy: pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
					return okResponse(r.Raw())
				}),
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				body := &closeCountingBody{Reader: strings.NewReader("payload")}
				pl := pipeline.New(transporterFunc(func(*http.Request) (*http.Response, error) {
					t.Fatal("transport should not be called")
					return nil, nil
				}), tc.policy)
				req, _ := http.NewRequest(http.MethodPost, "https://example.test/", body)
				resp, err := pl.Do(req)
				if tc.wantErr {
					if err == nil {
						t.Fatal("expected error")
					}
				} else {
					if err != nil {
						t.Fatalf("Do: %v", err)
					}
					t.Cleanup(func() { _ = resp.Body.Close() })
				}
				if got := body.closes.Load(); got != 1 {
					t.Fatalf("request body closed %d times, want 1", got)
				}
			})
		}
	})

	t.Run("transport-owned body is not double-closed", func(t *testing.T) {
		t.Parallel()

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(srv.Close)

		body := &closeCountingBody{Reader: strings.NewReader("hello")}
		pl := pipeline.New(srv.Client())
		req, _ := http.NewRequest(http.MethodPost, srv.URL, body)
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if got := body.closes.Load(); got != 1 {
			t.Fatalf("request body closed %d times, want 1", got)
		}
	})

	t.Run("rewound bodies that fail before transport are closed", func(t *testing.T) {
		t.Parallel()

		b0 := &closeCountingBody{Reader: strings.NewReader("payload")}
		b1 := &closeCountingBody{Reader: strings.NewReader("payload")}
		b2 := &closeCountingBody{Reader: strings.NewReader("payload")}
		rewound := []*closeCountingBody{b1, b2}
		idx := 0

		repeater := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			for i := 0; i < 3; i++ {
				resp, err := r.Next()
				if i == 2 {
					return resp, err
				}
			}
			return nil, nil
		})
		var gateCalls int
		failAfterFirst := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			gateCalls++
			if gateCalls > 1 {
				return nil, errors.New("token fetch failed")
			}
			return r.Next()
		})
		tr := transporterFunc(func(r *http.Request) (*http.Response, error) {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("")),
				Request:    r,
			}, nil
		})

		pl := pipeline.New(tr, repeater, failAfterFirst)
		req, _ := http.NewRequest(http.MethodPost, "https://example.test/", b0)
		req.GetBody = func() (io.ReadCloser, error) {
			b := rewound[idx]
			idx++
			return b, nil
		}
		if _, err := pl.Do(req); err == nil {
			t.Fatal("expected error from attempt 3")
		}
		for i, b := range []*closeCountingBody{b0, b1, b2} {
			if got := b.closes.Load(); got != 1 {
				t.Errorf("body[%d] closed %d times, want 1", i, got)
			}
		}
	})

	t.Run("rewind handles uncomparable body type without panicking", func(t *testing.T) {
		t.Parallel()

		var closes [2]atomic.Int32
		mk := func(i int) io.ReadCloser {
			return uncomparableBody{
				r:     strings.NewReader("data"),
				close: func() error { closes[i].Add(1); return nil },
			}
		}
		p := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			if err := r.RewindBody(); err != nil {
				return nil, err
			}
			return nil, errors.New("stop before transport")
		})

		pl := pipeline.New(transporterFunc(okResponse), p)
		req, _ := http.NewRequest(http.MethodPost, "https://example.test/", mk(0))
		req.GetBody = func() (io.ReadCloser, error) { return mk(1), nil }
		if _, err := pl.Do(req); err == nil {
			t.Fatal("expected error")
		}
		if closes[0].Load() != 1 || closes[1].Load() != 1 {
			t.Fatalf("closes = [%d, %d], want [1, 1]", closes[0].Load(), closes[1].Load())
		}
	})

	t.Run("rewind returning same body pointer does not prematurely close it", func(t *testing.T) {
		t.Parallel()

		body := &closeCountingBody{Reader: strings.NewReader("data")}
		var closedAtTransport int32
		p := pipeline.PolicyFunc(func(r *pipeline.Request) (*http.Response, error) {
			if err := r.RewindBody(); err != nil {
				return nil, err
			}
			return r.Next()
		})
		tr := transporterFunc(func(r *http.Request) (*http.Response, error) {
			closedAtTransport = body.closes.Load()
			_ = r.Body.Close()
			return okResponse(r)
		})

		pl := pipeline.New(tr, p)
		req, _ := http.NewRequest(http.MethodPost, "https://example.test/", body)
		req.GetBody = func() (io.ReadCloser, error) { return body, nil }
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if closedAtTransport != 0 {
			t.Fatalf("body was closed %d times before transport", closedAtTransport)
		}
		if got := body.closes.Load(); got != 1 {
			t.Fatalf("body closed %d times total, want 1", got)
		}
	})
}

func TestSecondNextSendsTheBody(t *testing.T) {
	t.Parallel()

	var bodies []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if bodies = append(bodies, string(b)); len(bodies) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)

	again := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		resp, err := req.Next()
		if err == nil && resp.StatusCode == http.StatusServiceUnavailable {
			return req.Next()
		}
		return resp, err
	})
	pl := pipeline.New(srv.Client(), again)
	req, _ := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader("payload"))
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if len(bodies) != 2 || bodies[0] != "payload" || bodies[1] != "payload" {
		t.Fatalf("bodies = %q (status %d), want [\"payload\" \"payload\"]", bodies, resp.StatusCode)
	}
}

func TestRepeatNextClosesPreviousResponseEvenOnRewindError(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		getBody func() (io.ReadCloser, error)
		wantSub string
	}{
		{
			name:    "nil GetBody",
			getBody: nil,
			wantSub: "not replayable",
		},
		{
			name: "GetBody returns error",
			getBody: func() (io.ReadCloser, error) {
				return nil, errors.New("seek failed")
			},
			wantSub: "seek failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			respBody := &closeCountingBody{Reader: strings.NewReader("first-resp")}
			var calls int
			tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Body:       respBody,
					Request:    req,
				}, nil
			})
			again := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
				if _, err := req.Next(); err != nil {
					return nil, err
				}
				return req.Next()
			})

			pl := pipeline.New(tr, again)
			req, _ := http.NewRequest(http.MethodPost, "https://example.test/", io.NopCloser(strings.NewReader("stream")))
			req.GetBody = tc.getBody

			_, err := pl.Do(req)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("err = %v, want error containing %q", err, tc.wantSub)
			}
			if calls != 1 {
				t.Fatalf("transport calls = %d, want 1 (rewind error must skip downstream)", calls)
			}
			if got := respBody.closes.Load(); got != 1 {
				t.Fatalf("previous response body closed %d times, want 1", got)
			}
		})
	}
}

func TestExplicitRewindNotDuplicatedAndThirdNextRewinds(t *testing.T) {
	t.Parallel()

	respBodies := []*closeCountingBody{
		{Reader: strings.NewReader("r1")},
		{Reader: strings.NewReader("r2")},
		{Reader: strings.NewReader("r3")},
	}
	var sentBodies []string
	tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		i := len(sentBodies)
		sentBodies = append(sentBodies, string(b))
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       respBodies[i],
			Request:    req,
		}, nil
	})

	three := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		if _, err := req.Next(); err != nil {
			return nil, err
		}
		if err := req.RewindBody(); err != nil {
			return nil, err
		}
		if _, err := req.Next(); err != nil {
			return nil, err
		}
		// Third Next without explicit RewindBody must auto-rewind again.
		return req.Next()
	})

	var getBodyCalls int
	req, _ := http.NewRequest(http.MethodPost, "https://example.test/", strings.NewReader("payload"))
	origGetBody := req.GetBody
	req.GetBody = func() (io.ReadCloser, error) {
		getBodyCalls++
		return origGetBody()
	}

	pl := pipeline.New(tr, three)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if !slices.Equal(sentBodies, []string{"payload", "payload", "payload"}) {
		t.Fatalf("sentBodies = %q, want three \"payload\" copies", sentBodies)
	}
	if getBodyCalls != 2 {
		t.Fatalf("GetBody calls = %d, want 2 (no duplicate rewind on 2nd Next, auto-rewind on 3rd)", getBodyCalls)
	}
	if got := respBodies[0].closes.Load(); got != 1 {
		t.Errorf("resp 1 closed %d times, want 1", got)
	}
	if got := respBodies[1].closes.Load(); got != 1 {
		t.Errorf("resp 2 closed %d times, want 1", got)
	}
	if got := respBodies[2].closes.Load(); got != 0 {
		t.Errorf("resp 3 closed %d times before caller close, want 0", got)
	}
}

func TestRepeatNextSkipsAlreadyClearedResponseBody(t *testing.T) {
	t.Parallel()

	b1 := &closeCountingBody{Reader: strings.NewReader("r1")}
	b2 := &closeCountingBody{Reader: strings.NewReader("r2")}
	calls := 0
	tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: b1, Request: req}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Body: b2, Request: req}, nil
	})
	manualClose := pipeline.PolicyFunc(func(req *pipeline.Request) (*http.Response, error) {
		resp, err := req.Next()
		if err != nil {
			return nil, err
		}
		_ = resp.Body.Close()
		resp.Body = nil
		return req.Next()
	})

	pl := pipeline.New(tr, manualClose)
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if got := b1.closes.Load(); got != 1 {
		t.Fatalf("resp 1 body closed %d times, want 1", got)
	}
}

type brokenNilPolicy struct{}

func (brokenNilPolicy) Do(*pipeline.Request) (*http.Response, error) { return nil, nil }

type brokenNilTransport struct{}

func (brokenNilTransport) Do(*http.Request) (*http.Response, error) { return nil, nil }

func TestMissingResponseAndNilBodyGuards(t *testing.T) {
	t.Parallel()

	t.Run("policy returning nil response and nil error names policy type", func(t *testing.T) {
		t.Parallel()

		pl := pipeline.New(transporterFunc(okResponse), brokenNilPolicy{})
		req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
		resp, err := pl.Do(req)
		if resp != nil {
			t.Fatalf("resp = %v, want nil", resp)
		}
		if err == nil || !strings.Contains(err.Error(), "brokenNilPolicy") {
			t.Fatalf("err = %v, want error naming brokenNilPolicy", err)
		}
	})

	t.Run("transport returning nil response and nil error names transport type", func(t *testing.T) {
		t.Parallel()

		pl := pipeline.New(brokenNilTransport{})
		req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
		resp, err := pl.Do(req)
		if resp != nil {
			t.Fatalf("resp = %v, want nil", resp)
		}
		if err == nil || !strings.Contains(err.Error(), "brokenNilTransport") {
			t.Fatalf("err = %v, want error naming brokenNilTransport", err)
		}
		if strings.Contains(err.Error(), "transportPolicy") {
			t.Fatalf("err = %v, must name caller's transport type rather than internal transportPolicy", err)
		}
	})

	t.Run("nil response body with nil error becomes http.NoBody", func(t *testing.T) {
		t.Parallel()

		tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNoContent, Request: req}, nil
		})
		pl := pipeline.New(tr)
		req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })

		if resp.Body != http.NoBody {
			t.Fatalf("resp.Body = %T, want http.NoBody", resp.Body)
		}
	})

	t.Run("nil response body with non-nil error becomes http.NoBody", func(t *testing.T) {
		t.Parallel()

		wantErr := errors.New("redirect refused")
		tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusFound, Request: req}, wantErr
		})
		pl := pipeline.New(tr)
		req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
		resp, err := pl.Do(req)
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
		if resp == nil || resp.Body != http.NoBody {
			t.Fatalf("resp = %v (Body=%v), want Body == http.NoBody", resp, resp.Body)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
	})
}
