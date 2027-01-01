// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth_test

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"runtime"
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
	// Drop the first policy and run GC while cred stays alive: the second policy
	// must still derive the same key and reuse the cached token.
	runtime.GC()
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

// recordingCache wraps an InMemoryTokenCache and records every key seen on Get/Set.
type recordingCache struct {
	inner *auth.InMemoryTokenCache

	mu      sync.Mutex
	getKeys []string
	setKeys []string
}

func newRecordingCache() *recordingCache {
	return &recordingCache{inner: auth.NewInMemoryTokenCache()}
}

func (c *recordingCache) Get(key string) (auth.AccessToken, bool) {
	c.mu.Lock()
	c.getKeys = append(c.getKeys, key)
	c.mu.Unlock()
	return c.inner.Get(key)
}

func (c *recordingCache) Set(key string, token auth.AccessToken) {
	c.mu.Lock()
	c.setKeys = append(c.setKeys, key)
	c.mu.Unlock()
	c.inner.Set(key, token)
}

func (c *recordingCache) lastKey() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.getKeys) == 0 {
		return ""
	}
	return c.getKeys[len(c.getKeys)-1]
}

func runBearerRequest(p *auth.BearerTokenPolicy) (string, error) {
	var authz string
	transport := transporterFunc(func(req *http.Request) (*http.Response, error) {
		authz = req.Header.Get(header.Authorization)
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
	})
	pl := pipeline.New(transport, p)
	req, err := http.NewRequest(http.MethodGet, "https://api.example.test/", nil)
	if err != nil {
		return "", err
	}
	resp, err := pl.Do(req)
	if err != nil {
		return "", err
	}
	_ = resp.Body.Close()
	return authz, nil
}

func doBearerRequest(t *testing.T, p *auth.BearerTokenPolicy) string {
	t.Helper()

	authz, err := runBearerRequest(p)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	return authz
}

type (
	tenantA string
	tenantB string
)

func (a tenantA) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: "A:" + string(a)}, nil
}

func (b tenantB) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: "B:" + string(b)}, nil
}

type funcCred func(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error)

func (f funcCred) GetToken(ctx context.Context, opts auth.TokenRequestOptions) (auth.AccessToken, error) {
	return f(ctx, opts)
}

func TestBearerSharedCacheIsolatesDistinctCredentials(t *testing.T) {
	t.Parallel()

	fn := func(token string) funcCred {
		return func(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
			return auth.AccessToken{Token: token}, nil
		}
	}
	exp := time.Now().Add(time.Hour)

	cases := []struct {
		name         string
		credA, credB auth.TokenCredential
		wantA, wantB string
	}{
		{
			name:  "pointers",
			credA: &countingCredential{token: "a", exp: exp},
			credB: &countingCredential{token: "b", exp: exp},
			wantA: "Bearer a",
			wantB: "Bearer b",
		},
		{
			name:  "types with the same underlying value",
			credA: tenantA("same"),
			credB: tenantB("same"),
			wantA: "Bearer A:same",
			wantB: "Bearer B:same",
		},
		{
			name:  "functions",
			credA: fn("a"),
			credB: fn("b"),
			wantA: "Bearer a",
			wantB: "Bearer b",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cache := auth.NewInMemoryTokenCache()
			// The second round reads a cache that both credentials have filled.
			for range 2 {
				if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tc.credA, cache, "api")); got != tc.wantA {
					t.Errorf("credA sent %q, want %q", got, tc.wantA)
				}
				if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tc.credB, cache, "api")); got != tc.wantB {
					t.Errorf("credB sent %q, want %q", got, tc.wantB)
				}
			}
		})
	}
}

func TestBearerClonesCallerScopesSlice(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		build func(cred auth.TokenCredential, scopes []string) *auth.BearerTokenPolicy
	}{
		{
			name: "NewBearerTokenPolicy",
			build: func(cred auth.TokenCredential, scopes []string) *auth.BearerTokenPolicy {
				return auth.NewBearerTokenPolicy(cred, scopes...)
			},
		},
		{
			name: "NewBearerTokenPolicyWithCache",
			build: func(cred auth.TokenCredential, scopes []string) *auth.BearerTokenPolicy {
				return auth.NewBearerTokenPolicyWithCache(cred, auth.NewInMemoryTokenCache(), scopes...)
			},
		},
		{
			name: "NewCachedBearerTokenPolicy",
			build: func(cred auth.TokenCredential, scopes []string) *auth.BearerTokenPolicy {
				return auth.NewCachedBearerTokenPolicy(auth.NewInMemoryTokenCache(), "id", cred, scopes...)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var seenScopes []string
			cred := funcCred(func(_ context.Context, opts auth.TokenRequestOptions) (auth.AccessToken, error) {
				seenScopes = append([]string(nil), opts.Scopes...)
				return auth.AccessToken{Token: "tok"}, nil
			})
			scopes := []string{"read", "write"}
			p := tc.build(cred, scopes)
			scopes[0] = "mutated"

			_ = doBearerRequest(t, p)
			if len(seenScopes) != 2 || seenScopes[0] != "read" || seenScopes[1] != "write" {
				t.Fatalf("GetToken saw scopes %v, want [read write]", seenScopes)
			}
		})
	}
}

func TestBearerCacheKeyIsHexAndRedactsSecret(t *testing.T) {
	t.Parallel()

	const secret = "super-secret-bearer-value"
	cases := []struct {
		name  string
		build func(cache auth.TokenCache) *auth.BearerTokenPolicy
	}{
		{
			name: "NewBearerTokenPolicyWithCache",
			build: func(cache auth.TokenCache) *auth.BearerTokenPolicy {
				return auth.NewBearerTokenPolicyWithCache(auth.StaticToken(secret), cache, "api")
			},
		},
		{
			name: "NewCachedBearerTokenPolicy",
			build: func(cache auth.TokenCache) *auth.BearerTokenPolicy {
				return auth.NewCachedBearerTokenPolicy(cache, secret, auth.StaticToken(secret), "api")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cache := newRecordingCache()
			doBearerRequest(t, tc.build(cache))
			key := cache.lastKey()
			if strings.Contains(key, secret) {
				t.Errorf("cache key %q contains the raw secret", key)
			}
			if raw, err := hex.DecodeString(key); err != nil || len(raw) != 32 {
				t.Errorf("cache key %q is not a 32-byte hex digest (err = %v)", key, err)
			}
		})
	}
}

func TestNewCachedBearerTokenPolicyPanics(t *testing.T) {
	t.Parallel()

	cache := auth.NewInMemoryTokenCache()
	cred := auth.StaticToken("tok")
	cases := []struct {
		name     string
		cache    auth.TokenCache
		identity string
		cred     auth.TokenCredential
	}{
		{name: "nil cache", cache: nil, identity: "tenant-a", cred: cred},
		{name: "empty identity", cache: cache, identity: "", cred: cred},
		{name: "nil credential", cache: cache, identity: "tenant-a", cred: nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if recover() == nil {
					t.Error("expected a panic")
				}
			}()
			_ = auth.NewCachedBearerTokenPolicy(tc.cache, tc.identity, tc.cred, "api")
		})
	}
}

func TestNewCachedBearerTokenPolicySharesByIdentity(t *testing.T) {
	t.Parallel()

	cache := auth.NewInMemoryTokenCache()

	// Two policies with the same identity+scopes share a token even with different
	// credential instances (modeling separate processes or restarts).
	cred1 := &countingCredential{token: "named-tok-a", exp: time.Now().Add(time.Hour)}
	cred2 := &countingCredential{token: "should-not-be-called", exp: time.Now().Add(time.Hour)}

	got1 := doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "tenant-a", cred1, "api"))
	got2 := doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "tenant-a", cred2, "api"))
	if got1 != "Bearer named-tok-a" || got2 != "Bearer named-tok-a" {
		t.Fatalf("got (%q, %q), want both Bearer named-tok-a", got1, got2)
	}
	if cred1.calls != 1 || cred2.calls != 0 {
		t.Fatalf("calls = (%d, %d), want (1, 0)", cred1.calls, cred2.calls)
	}

	// Different identity is isolated.
	credB := &countingCredential{token: "named-tok-b", exp: time.Now().Add(time.Hour)}
	gotB := doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "tenant-b", credB, "api"))
	if gotB != "Bearer named-tok-b" {
		t.Fatalf("tenant-b got %q, want Bearer named-tok-b", gotB)
	}

	// A token without an expiry outlives the credential it came from.
	for _, tok := range []auth.StaticToken{"old", "rotated"} {
		if got := doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "static", tok, "api")); got != "Bearer old" {
			t.Errorf("credential %q: got %q, want the cached Bearer old", tok, got)
		}
	}
}

func TestBearerSharedCacheConcurrent(t *testing.T) {
	t.Parallel()

	cache := auth.NewInMemoryTokenCache()
	creds := []*countingCredential{
		{token: "t0", exp: time.Now().Add(time.Hour)},
		{token: "t1", exp: time.Now().Add(time.Hour)},
		{token: "t2", exp: time.Now().Add(time.Hour)},
	}

	var wg sync.WaitGroup
	for i := range 30 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cred := creds[idx%len(creds)]
			p := auth.NewBearerTokenPolicyWithCache(cred, cache, "api")
			got, err := runBearerRequest(p)
			if err != nil {
				t.Errorf("goroutine %d Do: %v", idx, err)
				return
			}
			want := "Bearer " + cred.token
			if got != want {
				t.Errorf("goroutine %d got %q, want %q", idx, got, want)
			}
		}(i)
	}
	wg.Wait()

	for i, c := range creds {
		if c.calls < 1 {
			t.Errorf("cred[%d].calls = %d, want >= 1", i, c.calls)
		}
	}
}

type timeoutNetErr struct{}

func (timeoutNetErr) Error() string   { return "i/o timeout" }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return false }

func TestBearerRedactsGetTokenURLError(t *testing.T) {
	t.Parallel()

	cause := timeoutNetErr{}
	cases := []struct {
		name string
		err  error
	}{
		{
			name: "direct *url.Error",
			err: &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
				Op:  "Post",
				URL: "https://user:pass@idp.example.test/oauth/token?client_secret=s3cret",
				Err: cause,
			},
		},
		{
			name: "wrapped *url.Error",
			err: fmt.Errorf("oidc: %w", &url.Error{ //nolint:gosec // G101: synthetic URL with credentials to verify redaction
				Op:  "Post",
				URL: "https://user:pass@idp.example.test/oauth/token?client_secret=s3cret",
				Err: cause,
			}),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			pl := pipeline.New(
				transporterFunc(func(req *http.Request) (*http.Response, error) {
					t.Fatal("transport should not be reached when GetToken fails")
					return nil, nil
				}),
				auth.NewBearerTokenPolicy(errCredential{err: tc.err}),
			)

			req, _ := http.NewRequest(http.MethodGet, "https://api.example.test/v1/items", nil)
			_, err := pl.Do(req)
			if err == nil {
				t.Fatal("expected error from failing GetToken")
			}
			for _, secret := range []string{"user", "pass", "s3cret"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("Error() %q leaked %q", err.Error(), secret)
				}
			}
			var ue *url.Error
			if !errors.As(err, &ue) {
				t.Fatalf("errors.As(*url.Error) failed on %v", err)
			}
			if ue.Op != "Post" {
				t.Errorf("ue.Op = %q, want Post", ue.Op)
			}
			if ue.URL != "https://idp.example.test/oauth/token?client_secret=REDACTED" {
				t.Errorf("ue.URL = %q, want redacted URL", ue.URL)
			}
			if !errors.Is(err, cause) {
				t.Error("errors.Is lost underlying cause")
			}
			var ne net.Error
			if !errors.As(err, &ne) || !ne.Timeout() {
				t.Error("net.Error.Timeout() = false, want true")
			}
		})
	}
}
