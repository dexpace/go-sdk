// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dexpace/go-sdk/auth"
	"github.com/dexpace/go-sdk/header"
	"github.com/dexpace/go-sdk/pipeline"
)

type transporterFunc func(*http.Request) (*http.Response, error)

func (f transporterFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

// countingCredential records how many times GetToken is called.
type countingCredential struct {
	token string
	exp   time.Time

	mu    sync.Mutex
	calls int
}

func (c *countingCredential) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return auth.AccessToken{Token: c.token, ExpiresOn: c.exp}, nil
}

func TestBearerAttachesHeaderAndCaches(t *testing.T) {
	t.Parallel()

	var seen string
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		seen = req.Header.Get(header.Authorization)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	})

	cred := &countingCredential{token: "abc123", exp: time.Now().Add(time.Hour)}
	pl := pipeline.New(transport, auth.NewBearerTokenPolicy(cred, "scope/.default"))

	for range 3 {
		req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		_ = resp.Body.Close()
	}

	if seen != "Bearer abc123" {
		t.Fatalf("Authorization = %q, want %q", seen, "Bearer abc123")
	}
	if cred.calls != 1 {
		t.Fatalf("GetToken calls = %d, want 1 (token should be cached)", cred.calls)
	}
}

func TestBearerRefusesInsecureScheme(t *testing.T) {
	t.Parallel()

	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		t.Fatal("transport should not be reached for an insecure request")
		return nil, nil
	})
	pl := pipeline.New(transport, auth.NewBearerTokenPolicy(auth.StaticToken("x")))

	req, _ := http.NewRequest(http.MethodGet, "http://api.example.test/", nil)
	_, err := pl.Do(req)
	if !errors.Is(err, auth.ErrInsecureTransport) {
		t.Fatalf("err = %v, want ErrInsecureTransport", err)
	}
}

func TestBearerPropagatesCredentialError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("token endpoint down")
	cred := errCredential{err: wantErr}
	pl := pipeline.New(
		transporterFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
		}),
		auth.NewBearerTokenPolicy(cred),
	)

	req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
	if _, err := pl.Do(req); !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
}

func TestBearerSharedCacheReusesToken(t *testing.T) {
	t.Parallel()

	cred := &countingCredential{token: "tok", exp: time.Now().Add(time.Hour)}
	cache := auth.NewInMemoryTokenCache()

	run := func(p *auth.BearerTokenPolicy) {
		transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		})
		pl := pipeline.New(transport, p)
		req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		_ = resp.Body.Close()
	}

	run(auth.NewBearerTokenPolicyWithCache(cred, cache, "scope/.default"))
	run(auth.NewBearerTokenPolicyWithCache(cred, cache, "scope/.default"))

	if cred.calls != 1 {
		t.Fatalf("GetToken calls = %d, want 1 (shared cache reuses the token)", cred.calls)
	}
}

type errCredential struct{ err error }

func (e errCredential) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{}, e.err
}

func TestBearerRefetchesNearExpiryToken(t *testing.T) {
	t.Parallel()

	// Token expires in one minute — inside the five-minute freshness window, so it
	// is never considered fresh and must be re-fetched on every request.
	cred := &countingCredential{token: "tok", exp: time.Now().Add(time.Minute)}
	pl := pipeline.New(
		transporterFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}),
		auth.NewBearerTokenPolicy(cred, "scope"),
	)
	for range 2 {
		req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
		resp, err := pl.Do(req)
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		_ = resp.Body.Close()
	}
	if cred.calls != 2 {
		t.Fatalf("GetToken calls = %d, want 2 (near-expiry token re-fetched each request)", cred.calls)
	}
}

// recordingTokenCache wraps an InMemoryTokenCache and records Set calls so tests
// stay decoupled from the internal cache-key format. When hasSeed is true, Get
// returns seedToken on a miss to simulate an externally seeded cache entry.
type recordingTokenCache struct {
	inner *auth.InMemoryTokenCache

	mu        sync.Mutex
	sets      int
	hasSeed   bool
	seedToken auth.AccessToken
}

func newRecordingTokenCache() *recordingTokenCache {
	return &recordingTokenCache{inner: auth.NewInMemoryTokenCache()}
}

func (c *recordingTokenCache) Get(key string) (auth.AccessToken, bool) {
	if tok, ok := c.inner.Get(key); ok {
		return tok, true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasSeed {
		return c.seedToken, true
	}
	return auth.AccessToken{}, false
}

func (c *recordingTokenCache) Set(key string, token auth.AccessToken) {
	c.mu.Lock()
	c.sets++
	c.mu.Unlock()
	c.inner.Set(key, token)
}

func (c *recordingTokenCache) setCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sets
}

func TestBearerRejectsEmptyTokenWithoutCachingIt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		token string
	}{
		{name: "empty", token: ""},
		{name: "spaces", token: "   "},
		{name: "tab", token: "\t"},
		{name: "crlf", token: "\r\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cred := &countingCredential{token: tc.token, exp: time.Now().Add(time.Hour)}
			cache := newRecordingTokenCache()
			var transportCalls int
			var sent string
			pl := pipeline.New(transporterFunc(func(req *http.Request) (*http.Response, error) {
				transportCalls++
				sent = req.Header.Get(header.Authorization)
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
			}), auth.NewBearerTokenPolicyWithCache(cred, cache, "scope"))

			req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
			resp, err := pl.Do(req)
			if resp != nil {
				t.Cleanup(func() { _ = resp.Body.Close() })
			}
			if !errors.Is(err, auth.ErrEmptyToken) {
				t.Fatalf("Do error = %v, want auth.ErrEmptyToken", err)
			}
			if transportCalls != 0 {
				t.Errorf("transport calls = %d, want 0", transportCalls)
			}
			if cache.setCount() != 0 {
				t.Errorf("cache Set calls = %d, want 0", cache.setCount())
			}

			cred.token = "recovered"
			for range 2 {
				req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
				resp, err := pl.Do(req)
				if err != nil {
					t.Fatalf("Do after recovery: %v", err)
				}
				t.Cleanup(func() { _ = resp.Body.Close() })
			}
			if sent != "Bearer recovered" {
				t.Errorf("after recovery: Authorization = %q, want %q", sent, "Bearer recovered")
			}
			if transportCalls != 2 {
				t.Errorf("after recovery: transport calls = %d, want 2", transportCalls)
			}
			if cred.calls != 2 {
				t.Errorf("after recovery: GetToken calls = %d, want 2", cred.calls)
			}
			if cache.setCount() != 1 {
				t.Errorf("after recovery: cache Set calls = %d, want 1", cache.setCount())
			}
		})
	}
}

func TestBearerRefetchesSeededEmptyOrBlankCachedToken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		seeded string
	}{
		{name: "empty", seeded: ""},
		{name: "spaces", seeded: "   "},
		{name: "tab_crlf", seeded: "\t\r\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cred := &countingCredential{token: "", exp: time.Now().Add(time.Hour)}
			cache := newRecordingTokenCache()
			cache.hasSeed = true
			cache.seedToken = auth.AccessToken{Token: tc.seeded, ExpiresOn: time.Now().Add(time.Hour)}

			var transportCalls int
			var sent string
			pl := pipeline.New(transporterFunc(func(req *http.Request) (*http.Response, error) {
				transportCalls++
				sent = req.Header.Get(header.Authorization)
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
			}), auth.NewBearerTokenPolicyWithCache(cred, cache, "scope"))

			// Seeded blank cache entry must be treated as stale and trigger re-fetch;
			// when credential also returns empty, return ErrEmptyToken without caching.
			req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
			resp, err := pl.Do(req)
			if resp != nil {
				t.Cleanup(func() { _ = resp.Body.Close() })
			}
			if !errors.Is(err, auth.ErrEmptyToken) {
				t.Fatalf("Do error = %v, want auth.ErrEmptyToken", err)
			}
			if cred.calls != 1 {
				t.Errorf("GetToken calls = %d, want 1 (seeded blank token should trigger re-fetch)", cred.calls)
			}
			if transportCalls != 0 {
				t.Errorf("transport calls = %d, want 0", transportCalls)
			}
			if cache.setCount() != 0 {
				t.Errorf("cache Set calls = %d, want 0", cache.setCount())
			}

			// Once credential supplies a valid token, re-fetch succeeds and caches it.
			cred.token = "valid"
			for range 2 {
				req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
				resp, err := pl.Do(req)
				if err != nil {
					t.Fatalf("Do after recovery: %v", err)
				}
				t.Cleanup(func() { _ = resp.Body.Close() })
			}
			if sent != "Bearer valid" {
				t.Errorf("after recovery: Authorization = %q, want %q", sent, "Bearer valid")
			}
			if transportCalls != 2 {
				t.Errorf("after recovery: transport calls = %d, want 2", transportCalls)
			}
			if cred.calls != 2 {
				t.Errorf("after recovery: GetToken calls = %d, want 2", cred.calls)
			}
			if cache.setCount() != 1 {
				t.Errorf("after recovery: cache Set calls = %d, want 1", cache.setCount())
			}
		})
	}
}
