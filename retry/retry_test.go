// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package retry_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dexpace/go-sdk/idempotency"
	"github.com/dexpace/go-sdk/pipeline"
	"github.com/dexpace/go-sdk/retry"
	"github.com/dexpace/go-sdk/transport"
)

type transporterFunc func(*http.Request) (*http.Response, error)

func (f transporterFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

func statusResponse(req *http.Request, code int) *http.Response {
	return &http.Response{
		StatusCode: code,
		Header:     http.Header{},
		Body:       io.NopCloser(strings.NewReader("")),
		Request:    req,
	}
}

// fastOptions keeps backoff negligible so tests stay quick.
func fastOptions(maxRetries int) retry.Options {
	return retry.Options{
		MaxRetries: maxRetries,
		BaseDelay:  time.Microsecond,
		MaxDelay:   time.Millisecond,
	}
}

func TestRetriesThenSucceeds(t *testing.T) {
	t.Parallel()

	calls := 0
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		if calls < 3 {
			return statusResponse(req, http.StatusServiceUnavailable), nil
		}
		return statusResponse(req, http.StatusOK), nil
	})

	pl := pipeline.New(transport, retry.NewPolicy(fastOptions(5)))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if calls != 3 {
		t.Fatalf("transport calls = %d, want 3", calls)
	}
}

func TestStopsAtMaxRetries(t *testing.T) {
	t.Parallel()

	calls := 0
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return statusResponse(req, http.StatusBadGateway), nil
	})

	pl := pipeline.New(transport, retry.NewPolicy(fastOptions(2)))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	// 1 initial attempt + 2 retries = 3 calls.
	if calls != 3 {
		t.Fatalf("transport calls = %d, want 3", calls)
	}
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
}

func TestDoesNotRetryNonRetryableStatus(t *testing.T) {
	t.Parallel()

	calls := 0
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return statusResponse(req, http.StatusBadRequest), nil
	})

	pl := pipeline.New(transport, retry.NewPolicy(fastOptions(5)))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1", calls)
	}
}

func TestRetriesTransportError(t *testing.T) {
	t.Parallel()

	calls := 0
	wantErr := errors.New("dial failed")
	transport := transporterFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, wantErr
	})

	pl := pipeline.New(transport, retry.NewPolicy(fastOptions(2)))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	_, err := pl.Do(req)
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if calls != 3 {
		t.Fatalf("transport calls = %d, want 3", calls)
	}
}

func TestDoesNotRetryContextCancellation(t *testing.T) {
	t.Parallel()

	calls := 0
	transport := transporterFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, context.Canceled
	})

	pl := pipeline.New(transport, retry.NewPolicy(fastOptions(5)))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	_, err := pl.Do(req)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1", calls)
	}
}

// countingTransport always fails with a transport error and records attempts.
func countingTransport(calls *int) transporterFunc {
	return func(*http.Request) (*http.Response, error) {
		*calls++
		return nil, errors.New("dial tcp: connection refused")
	}
}

func TestRetriesGetOnTransportError(t *testing.T) {
	t.Parallel()

	var calls int
	pl := pipeline.New(countingTransport(&calls),
		retry.NewPolicy(retry.Options{MaxRetries: 2, BaseDelay: 1, MaxDelay: 1}))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	_, _ = pl.Do(req)

	if calls != 3 { // initial + 2 retries
		t.Fatalf("GET attempts = %d, want 3", calls)
	}
}

func TestDoesNotRetryUnkeyedPost(t *testing.T) {
	t.Parallel()

	var calls int
	pl := pipeline.New(countingTransport(&calls),
		retry.NewPolicy(retry.Options{MaxRetries: 2, BaseDelay: 1, MaxDelay: 1}))
	req, _ := http.NewRequest(http.MethodPost, "https://example.test/", nil)
	_, _ = pl.Do(req)

	if calls != 1 { // no retries for a non-idempotent POST
		t.Fatalf("unkeyed POST attempts = %d, want 1", calls)
	}
}

func TestRetriesKeyedPost(t *testing.T) {
	t.Parallel()

	var keys []string
	tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
		keys = append(keys, req.Header.Get("Idempotency-Key"))
		return nil, errors.New("dial tcp: connection refused")
	})
	pl := pipeline.New(tr,
		idempotency.NewPolicy(idempotency.Options{}),
		retry.NewPolicy(retry.Options{MaxRetries: 2, BaseDelay: 1, MaxDelay: 1}))
	req, _ := http.NewRequest(http.MethodPost, "https://example.test/", nil)
	_, _ = pl.Do(req)

	if len(keys) != 3 { // POST is retry-safe because it carries an idempotency key
		t.Fatalf("keyed POST attempts = %d, want 3", len(keys))
	}
	if keys[0] == "" {
		t.Fatal("first attempt missing Idempotency-Key")
	}
	for i, k := range keys[1:] {
		if k != keys[0] {
			t.Fatalf("attempt %d Idempotency-Key = %q, want %q", i+2, k, keys[0])
		}
	}
	if got := req.Header.Get("Idempotency-Key"); got != "" {
		t.Fatalf("caller request gained Idempotency-Key = %q", got)
	}
}

func TestMisorderedIdempotencyInsideRetryDoesNotSendMultipleKeys(t *testing.T) {
	t.Parallel()

	var keys []string
	tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
		keys = append(keys, req.Header.Get("Idempotency-Key"))
		return nil, errors.New("dial tcp: connection refused")
	})
	// Deliberately misordered (retry before idempotency): values and headers set
	// by an inner policy must not leak back to retry and cause a POST to go out
	// with multiple distinct idempotency keys.
	pl := pipeline.New(tr,
		retry.NewPolicy(retry.Options{MaxRetries: 2, BaseDelay: 1, MaxDelay: 1}),
		idempotency.NewPolicy(idempotency.Options{}))
	req, _ := http.NewRequest(http.MethodPost, "https://example.test/", nil)
	_, _ = pl.Do(req)

	if len(keys) != 1 {
		t.Fatalf("POST attempts with idempotency inside retry = %d (keys=%v), want 1", len(keys), keys)
	}
}

func TestRetriesPostOn5xx(t *testing.T) {
	t.Parallel()

	var calls int
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		code := http.StatusOK
		if calls < 3 {
			code = http.StatusInternalServerError
		}
		return statusResponse(req, code), nil
	})
	pl := pipeline.New(transport,
		retry.NewPolicy(retry.Options{MaxRetries: 2, BaseDelay: 1, MaxDelay: 1}))
	req, _ := http.NewRequest(http.MethodPost, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if calls != 3 { // 500, 500, then 200 — POST retried on status despite no idempotency key
		t.Fatalf("POST 5xx attempts = %d, want 3", calls)
	}
}

func TestNegativeMaxRetriesDisablesRetry(t *testing.T) {
	t.Parallel()

	calls := 0
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		return statusResponse(req, http.StatusServiceUnavailable), nil
	})

	pl := pipeline.New(transport, retry.NewPolicy(retry.Options{MaxRetries: -1}))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1", calls)
	}
}

func TestKeyedPostWithNonReplayableBodyIsNotRetried(t *testing.T) {
	t.Parallel()

	var calls int
	pl := pipeline.New(countingTransport(&calls),
		idempotency.NewPolicy(idempotency.Options{}),
		retry.NewPolicy(retry.Options{MaxRetries: 2, BaseDelay: 1, MaxDelay: 1}))
	// An io.NopCloser body has no GetBody, so net/http cannot replay it.
	req, _ := http.NewRequest(http.MethodPost, "https://example.test/",
		io.NopCloser(strings.NewReader("body")))
	_, err := pl.Do(req)
	if err == nil {
		t.Fatal("expected error: a non-replayable body must block retry even with an idempotency key")
	}
	if !strings.Contains(err.Error(), "not replayable") {
		t.Fatalf("err = %v, want non-replayable rewind error", err)
	}
	if calls != 1 {
		t.Fatalf("transport calls = %d, want 1 (retry blocked by non-replayable body)", calls)
	}
}

type closeCountBody struct {
	io.Reader
	closes atomic.Int32
}

func (b *closeCountBody) Close() error {
	b.closes.Add(1)
	return nil
}

func TestRetryClosesDiscardedResponseOnce(t *testing.T) {
	t.Parallel()

	b1 := &closeCountBody{Reader: strings.NewReader("err-1")}
	b2 := &closeCountBody{Reader: strings.NewReader("err-2")}
	b3 := &closeCountBody{Reader: strings.NewReader("ok")}
	bodies := []*closeCountBody{b1, b2, b3}

	var calls int
	tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
		i := calls
		calls++
		code := http.StatusServiceUnavailable
		if i == 2 {
			code = http.StatusOK
		}
		return &http.Response{
			StatusCode: code,
			Header:     http.Header{},
			Body:       bodies[i],
			Request:    req,
		}, nil
	})

	pl := pipeline.New(tr, retry.NewPolicy(fastOptions(3)))
	req, _ := http.NewRequest(http.MethodGet, "https://example.test/", nil)
	resp, err := pl.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })

	if got := b1.closes.Load(); got != 1 {
		t.Errorf("attempt 1 response body closed %d times, want 1", got)
	}
	if got := b2.closes.Load(); got != 1 {
		t.Errorf("attempt 2 response body closed %d times, want 1", got)
	}
	if got := b3.closes.Load(); got != 0 {
		t.Errorf("final response body closed %d times before caller close, want 0", got)
	}
}

// Only a 3xx marks the pair as a refused redirect. A policy inside retry may also
// return a response with an error, for a mapped status or a body it could not read.
func TestErrorWithResponseIsFinalOnlyForRedirect(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("paired error")
	cases := []struct {
		name   string
		method string
		status int
		want   int
	}{
		{"refused redirect", http.MethodGet, http.StatusFound, 1},
		{"refused redirect with a configured status", http.MethodGet, http.StatusTemporaryRedirect, 1},
		{"mapped status", http.MethodGet, http.StatusServiceUnavailable, 3},
		{"mapped status, unkeyed POST", http.MethodPost, http.StatusServiceUnavailable, 1},
		{"unreadable body", http.MethodGet, http.StatusOK, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			tr := transporterFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				return statusResponse(req, tc.status), wantErr
			})
			req, _ := http.NewRequest(tc.method, "https://example.test/", nil)
			opts := fastOptions(2)
			opts.StatusCodes = []int{http.StatusTemporaryRedirect, http.StatusServiceUnavailable}
			resp, err := pipeline.New(tr, retry.NewPolicy(opts)).Do(req)
			if !errors.Is(err, wantErr) {
				t.Fatalf("err = %v, want %v", err, wantErr)
			}
			if resp == nil || resp.StatusCode != tc.status {
				t.Fatalf("resp = %v, want the %d response paired with the error", resp, tc.status)
			}
			t.Cleanup(func() { _ = resp.Body.Close() })
			if calls != tc.want {
				t.Fatalf("transport calls = %d, want %d", calls, tc.want)
			}
		})
	}
}

func TestDoesNotRetryRedirectLoop(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "/loop", http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	pl := pipeline.New(srv.Client(), retry.NewPolicy(fastOptions(3)))
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/loop", nil)
	resp, err := pl.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected redirect loop error")
	}
	if got := hits.Load(); got != 10 {
		t.Fatalf("redirect loop hits = %d, want 10 (must not retry refused redirect cap)", got)
	}
}

func TestDoesNotRetryRefusedHTTPSDowngrade(t *testing.T) {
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
		http.Redirect(w, r, plain.URL+"/plain", http.StatusFound)
	}))
	t.Cleanup(api.Close)

	tr := transport.New(transport.WithRoundTripper(api.Client().Transport))
	pl := pipeline.New(tr, retry.NewPolicy(fastOptions(3)))
	req, _ := http.NewRequest(http.MethodGet, api.URL+"/start", nil)
	_, err := pl.Do(req)
	if !errors.Is(err, transport.ErrHTTPSDowngrade) {
		t.Fatalf("err = %v, want ErrHTTPSDowngrade", err)
	}
	if got := apiHits.Load(); got != 1 {
		t.Fatalf("api hits = %d, want 1 (refused https downgrade must not be retried)", got)
	}
	if got := plainHits.Load(); got != 0 {
		t.Fatalf("plaintext hits = %d, want 0", got)
	}
}
