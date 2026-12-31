// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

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

type comparableStructCred struct {
	_      int // blank field ignored by Go ==
	tenant string
	role   int
	active bool
	flags  uint32
	ratio  float64
	cmplx  complex128
	fixed  [2]byte
	extra  any
}

func (c comparableStructCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.tenant}, nil
}

type ptrFieldCred struct {
	name  string
	state *int
}

func (c ptrFieldCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.name}, nil
}

type funcCred func(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error)

func (f funcCred) GetToken(ctx context.Context, opts auth.TokenRequestOptions) (auth.AccessToken, error) {
	return f(ctx, opts)
}

type sliceCred struct {
	token string
	tags  []string
}

func (c sliceCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.token}, nil
}

type nilablePtrCred struct {
	token string
}

func (c *nilablePtrCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	if c == nil {
		return auth.AccessToken{Token: "nil-a"}, nil
	}
	return auth.AccessToken{Token: c.token}, nil
}

type otherNilablePtrCred struct{}

func (*otherNilablePtrCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: "nil-b"}, nil
}

type zeroSizedCred struct{}

func (*zeroSizedCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: "zero-a"}, nil
}

type otherZeroSizedCred struct{}

func (*otherZeroSizedCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: "zero-b"}, nil
}

type chanFieldCred struct {
	token string
	ch    chan struct{}
}

func (c chanFieldCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.token}, nil
}

type unsafePtrFieldCred struct {
	token string
	ptr   unsafe.Pointer
}

func (c unsafePtrFieldCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.token}, nil
}

type reflectTypeCred struct {
	token string
	typ   reflect.Type
}

func (c reflectTypeCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.token}, nil
}

type reflectValueCred struct {
	token string
	val   reflect.Value
}

func (c reflectValueCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.token}, nil
}

type bytePtrCred struct {
	token string
	ptr   *byte
}

func (c bytePtrCred) GetToken(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
	return auth.AccessToken{Token: c.token}, nil
}

var (
	globalCredA = &countingCredential{token: "global-a", exp: time.Now().Add(time.Hour)}
	globalCredB = &countingCredential{token: "global-b", exp: time.Now().Add(time.Hour)}
	globalVal   = countingCredential{token: "global-val", exp: time.Now().Add(time.Hour)}
)

func TestBearerSharedCacheIsolatesDifferentPointerInstances(t *testing.T) {
	t.Parallel()

	cache := auth.NewInMemoryTokenCache()
	credA := &countingCredential{token: "tok-a", exp: time.Now().Add(time.Hour)}
	credB := &countingCredential{token: "tok-b", exp: time.Now().Add(time.Hour)}

	gotA := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(credA, cache, "api"))
	gotB := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(credB, cache, "api"))
	if gotA != "Bearer tok-a" || gotB != "Bearer tok-b" {
		t.Fatalf("got (%q, %q), want (Bearer tok-a, Bearer tok-b)", gotA, gotB)
	}
	if credA.calls != 1 || credB.calls != 1 {
		t.Fatalf("calls = (A:%d, B:%d), want (1, 1)", credA.calls, credB.calls)
	}
}

func TestBearerSharedCacheIsolatesDistinctTypesWithSameUnderlyingValue(t *testing.T) {
	t.Parallel()

	cache := auth.NewInMemoryTokenCache()
	gotA := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tenantA("same"), cache, "api"))
	gotB := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tenantB("same"), cache, "api"))
	if gotA != "Bearer A:same" {
		t.Fatalf("tenantA got %q, want Bearer A:same", gotA)
	}
	if gotB != "Bearer B:same" {
		t.Fatalf("tenantB got %q, want Bearer B:same", gotB)
	}
}

func TestBearerSharedCacheReusesValueAndComparableStructCredentials(t *testing.T) {
	t.Parallel()

	cache := newRecordingCache()

	// Value credential: same value reuses cached token (Set called once).
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tenantA("alpha"), cache, "api"))
	key1 := cache.lastKey()
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tenantA("alpha"), cache, "api"))
	key2 := cache.lastKey()
	if key1 != key2 {
		t.Fatalf("same value credential produced distinct keys: %q != %q", key1, key2)
	}
	if len(cache.setKeys) != 1 {
		t.Fatalf("cache.Set called %d times, want 1", len(cache.setKeys))
	}

	// Comparable struct credential: blank field ignored (distinct _ int values
	// 1 vs 2 via unkeyed literals), -0.0 == +0.0.
	c1 := comparableStructCred{
		1,
		"s1",
		2,
		true,
		7,
		0,
		complex(0, 0),
		[2]byte{1, 2},
		int(5),
	}
	c2 := comparableStructCred{
		2,
		"s1",
		2,
		true,
		7,
		math.Copysign(0, -1),
		complex(math.Copysign(0, -1), math.Copysign(0, -1)),
		[2]byte{1, 2},
		int(5),
	}
	if c1 != c2 {
		t.Fatal("c1 and c2 should compare equal under Go ==")
	}
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(c1, cache, "api"))
	sk1 := cache.lastKey()
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(c2, cache, "api"))
	sk2 := cache.lastKey()
	if sk1 != sk2 {
		t.Fatalf("equal comparable structs produced distinct keys: %q != %q", sk1, sk2)
	}

	// Different dynamic type inside interface field must isolate.
	c3 := c1
	c3.extra = int64(5)
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(c3, cache, "api"))
	if sk3 := cache.lastKey(); sk3 == sk1 {
		t.Fatal("different dynamic interface types collided")
	}

	// NaN must not equal NaN.
	nanCred := comparableStructCred{tenant: "nan", ratio: math.NaN()}
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(nanCred, cache, "api"))
	nk1 := cache.lastKey()
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(nanCred, cache, "api"))
	nk2 := cache.lastKey()
	if nk1 == nk2 {
		t.Fatal("NaN credential reused key across policies")
	}
}

func TestBearerSharedCacheNonComparableCredentialsDoNotPanicAndIsolate(t *testing.T) {
	t.Parallel()

	cache := newRecordingCache()

	// Func credential.
	fnA := funcCred(func(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
		return auth.AccessToken{Token: "fn-a"}, nil
	})
	fnB := funcCred(func(context.Context, auth.TokenRequestOptions) (auth.AccessToken, error) {
		return auth.AccessToken{Token: "fn-b"}, nil
	})
	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(fnA, cache, "api")); got != "Bearer fn-a" {
		t.Fatalf("fnA got %q", got)
	}
	fk1 := cache.lastKey()
	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(fnB, cache, "api")); got != "Bearer fn-b" {
		t.Fatalf("fnB got %q", got)
	}
	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(fnA, cache, "api")); got != "Bearer fn-a" {
		t.Fatalf("fnA second policy got %q", got)
	}
	if fk2 := cache.lastKey(); fk1 == fk2 {
		t.Fatal("non-comparable func credential reused key across policies")
	}

	// Struct containing slice.
	scA := sliceCred{token: "slice-a", tags: []string{"x"}}
	scB := sliceCred{token: "slice-b", tags: []string{"x"}}
	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(scA, cache, "api")); got != "Bearer slice-a" {
		t.Fatalf("scA got %q", got)
	}
	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(scB, cache, "api")); got != "Bearer slice-b" {
		t.Fatalf("scB got %q", got)
	}

	// Comparable struct whose interface field holds a non-comparable dynamic value.
	dynA := comparableStructCred{tenant: "dyn-a", extra: []string{"x"}}
	dynB := comparableStructCred{tenant: "dyn-b", extra: []string{"x"}}
	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(dynA, cache, "api")); got != "Bearer dyn-a" {
		t.Fatalf("dynA got %q", got)
	}
	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(dynB, cache, "api")); got != "Bearer dyn-b" {
		t.Fatalf("dynB got %q", got)
	}
}

func TestBearerSharedCacheSpecialCredentialShapes(t *testing.T) {
	t.Parallel()

	t.Run("global pointers", func(t *testing.T) {
		t.Parallel()

		cache := newRecordingCache()
		gotA1 := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(globalCredA, cache, "api"))
		keyA1 := cache.lastKey()
		gotA2 := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(globalCredA, cache, "api"))
		keyA2 := cache.lastKey()
		gotB := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(globalCredB, cache, "api"))
		keyB := cache.lastKey()
		gotV := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(&globalVal, cache, "api"))
		keyV := cache.lastKey()

		if gotA1 != "Bearer global-a" || gotA2 != "Bearer global-a" || gotB != "Bearer global-b" || gotV != "Bearer global-val" {
			t.Fatalf("unexpected headers: %q, %q, %q, %q", gotA1, gotA2, gotB, gotV)
		}
		if keyA1 != keyA2 {
			t.Fatalf("same global pointer produced distinct keys: %q != %q", keyA1, keyA2)
		}
		if keyA1 == keyB || keyA1 == keyV || keyB == keyV {
			t.Fatal("distinct global pointers collided")
		}
	})

	t.Run("nil typed pointers", func(t *testing.T) {
		t.Parallel()

		cache := newRecordingCache()
		var nilA *nilablePtrCred
		var nilB *otherNilablePtrCred
		nonNilA := &nilablePtrCred{token: "non-nil"}

		if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(nilA, cache, "api")); got != "Bearer nil-a" {
			t.Fatalf("nilA got %q", got)
		}
		keyNilA1 := cache.lastKey()
		if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(nilA, cache, "api")); got != "Bearer nil-a" {
			t.Fatalf("nilA second got %q", got)
		}
		keyNilA2 := cache.lastKey()
		if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(nilB, cache, "api")); got != "Bearer nil-b" {
			t.Fatalf("nilB got %q", got)
		}
		keyNilB := cache.lastKey()
		if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(nonNilA, cache, "api")); got != "Bearer non-nil" {
			t.Fatalf("nonNilA got %q", got)
		}
		keyNonNil := cache.lastKey()

		if keyNilA1 != keyNilA2 {
			t.Fatal("identical typed nil pointers should share cache key")
		}
		if keyNilA1 == keyNilB || keyNilA1 == keyNonNil {
			t.Fatal("distinct nil/non-nil pointers collided")
		}
	})

	t.Run("zero-sized pointers", func(t *testing.T) {
		t.Parallel()

		cache := newRecordingCache()
		zA := &zeroSizedCred{}
		var nilZA *zeroSizedCred
		zB := &otherZeroSizedCred{}

		if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(zA, cache, "api")); got != "Bearer zero-a" {
			t.Fatalf("zA got %q", got)
		}
		keyZA := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(nilZA, cache, "api"))
		keyNilZA := cache.lastKey()
		if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(zB, cache, "api")); got != "Bearer zero-b" {
			t.Fatalf("zB got %q", got)
		}
		keyZB := cache.lastKey()

		if keyZA == keyNilZA {
			t.Fatal("non-nil zero-sized pointer collided with nil pointer of same type")
		}
		if keyZA == keyZB {
			t.Fatal("distinct zero-sized pointer types collided")
		}
	})

	t.Run("comparable struct with pointer field", func(t *testing.T) {
		t.Parallel()

		cache := newRecordingCache()
		v1, v2 := 1, 1
		c1 := ptrFieldCred{name: "same", state: &v1}
		c1Copy := ptrFieldCred{name: "same", state: &v1}
		c2 := ptrFieldCred{name: "same", state: &v2}
		cNil := ptrFieldCred{name: "same", state: nil}

		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(c1, cache, "api"))
		k1 := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(c1Copy, cache, "api"))
		k1Copy := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(c2, cache, "api"))
		k2 := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(cNil, cache, "api"))
		kNil := cache.lastKey()

		if k1 != k1Copy {
			t.Fatal("structs with identical pointer field should share cache key")
		}
		if k1 == k2 || k1 == kNil || k2 == kNil {
			t.Fatal("structs with distinct pointer fields collided")
		}
	})

	t.Run("comparable struct with chan and unsafe.Pointer fields", func(t *testing.T) {
		t.Parallel()

		cache := newRecordingCache()
		ch1 := make(chan struct{})
		ch2 := make(chan struct{})
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(chanFieldCred{token: "c1", ch: ch1}, cache, "api"))
		kc1 := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(chanFieldCred{token: "c1", ch: ch1}, cache, "api"))
		kc1Dup := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(chanFieldCred{token: "c2", ch: ch2}, cache, "api"))
		kc2 := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(chanFieldCred{token: "cnil", ch: nil}, cache, "api"))
		kcNil := cache.lastKey()

		if kc1 != kc1Dup {
			t.Fatal("structs with same chan should share cache key")
		}
		if kc1 == kc2 || kc1 == kcNil || kc2 == kcNil {
			t.Fatal("structs with distinct chans collided")
		}

		// Non-nil unsafe.Pointer must not crash and must isolate.
		x := 42
		u1 := unsafePtrFieldCred{token: "u1", ptr: unsafe.Pointer(&x)} //nolint:gosec // G103: intentionally testing that a non-nil unsafe.Pointer field does not crash key derivation.
		uNil := unsafePtrFieldCred{token: "unil", ptr: nil}
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(u1, cache, "api"))
		ku1a := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(u1, cache, "api"))
		ku1b := cache.lastKey()
		doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(uNil, cache, "api"))
		kuNil := cache.lastKey()
		if ku1a == ku1b || ku1a == kuNil {
			t.Fatal("non-nil unsafe.Pointer should produce a fresh unique key")
		}
	})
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

func TestBearerCacheKeyRedactsSecretAndFramesScopes(t *testing.T) {
	t.Parallel()

	const secret = "super-secret-bearer-value"
	cache := newRecordingCache()

	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(auth.StaticToken(secret), cache, "a", "b"))
	keyAB := cache.lastKey()
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(auth.StaticToken(secret), cache, "a b"))
	keyASpaceB := cache.lastKey()
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(auth.StaticToken(secret), cache))
	keyEmpty := cache.lastKey()
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(auth.StaticToken(secret), cache, ""))
	keySingleEmpty := cache.lastKey()

	if strings.Contains(keyAB, secret) {
		t.Fatalf("cache key leaked raw secret: %q", keyAB)
	}
	if len(keyAB) != 64 {
		t.Fatalf("cache key length = %d, want 64 hex chars", len(keyAB))
	}
	for _, r := range keyAB {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			t.Fatalf("cache key %q is not lowercase hex", keyAB)
		}
	}
	if keyAB == keyASpaceB {
		t.Fatal(`scopes ["a", "b"] collided with ["a b"]`)
	}
	if keyEmpty == keySingleEmpty {
		t.Fatal(`scopes [] collided with [""]`)
	}
}

func TestNewCachedBearerTokenPolicyPanics(t *testing.T) {
	t.Parallel()

	t.Run("empty identity", func(t *testing.T) {
		t.Parallel()

		defer func() {
			if recover() == nil {
				t.Fatal("expected panic for empty identity")
			}
		}()
		_ = auth.NewCachedBearerTokenPolicy(auth.NewInMemoryTokenCache(), "", auth.StaticToken("tok"), "api")
	})

	t.Run("nil cache", func(t *testing.T) {
		t.Parallel()

		defer func() {
			if recover() == nil {
				t.Fatal("expected panic for nil cache")
			}
		}()
		_ = auth.NewCachedBearerTokenPolicy(nil, "tenant-a", auth.StaticToken("tok"), "api")
	})

	t.Run("nil credential", func(t *testing.T) {
		t.Parallel()

		defer func() {
			if recover() == nil {
				t.Fatal("expected panic for nil credential")
			}
		}()
		_ = auth.NewCachedBearerTokenPolicy(auth.NewInMemoryTokenCache(), "tenant-a", nil, "api")
	})
}

func TestNewCachedBearerTokenPolicySharingIsolationAndFraming(t *testing.T) {
	t.Parallel()

	cache := newRecordingCache()

	// Two policies with the same identity+scopes share a token even with different
	// credential instances (modeling separate processes or restarts).
	cred1 := &countingCredential{token: "named-tok-a", exp: time.Now().Add(time.Hour)}
	cred2 := &countingCredential{token: "should-not-be-called", exp: time.Now().Add(time.Hour)}

	got1 := doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "tenant-a", cred1, "api"))
	keyA := cache.lastKey()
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

	// Shifted identity/scope boundaries cannot collide.
	doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "a", auth.StaticToken("t1"), "b"))
	kAB := cache.lastKey()
	doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "a b", auth.StaticToken("t2")))
	kASpaceB := cache.lastKey()
	doBearerRequest(t, auth.NewCachedBearerTokenPolicy(cache, "a", auth.StaticToken("t3"), "b", ""))
	kABEmpty := cache.lastKey()
	if kAB == kASpaceB || kAB == kABEmpty || kASpaceB == kABEmpty {
		t.Fatal("shifted identity/scope boundaries collided")
	}

	// Named key cannot collide with auto-derived key on the same cache.
	doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tenantA("tenant-a"), cache, "api"))
	autoKey := cache.lastKey()
	if autoKey == keyA {
		t.Fatal("auto-derived key collided with named key")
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

func TestBearerSharedCacheNonHeapPointerCredentialsDoNotCrashAndIsolate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		credA auth.TokenCredential
		wantA string
		credB auth.TokenCredential
		wantB string
	}{
		{
			name:  "reflect.Type in .rodata",
			credA: reflectTypeCred{token: "type-a", typ: reflect.TypeFor[int]()},
			wantA: "Bearer type-a",
			credB: reflectTypeCred{token: "type-b", typ: reflect.TypeFor[int]()},
			wantB: "Bearer type-b",
		},
		{
			name:  "reflect.Value in .rodata",
			credA: reflectValueCred{token: "val-a", val: reflect.ValueOf("hello")},
			wantA: "Bearer val-a",
			credB: reflectValueCred{token: "val-b", val: reflect.ValueOf((*int)(nil))},
			wantB: "Bearer val-b",
		},
		{
			name:  "unsafe.StringData literal in .rodata",
			credA: bytePtrCred{token: "lit-a", ptr: unsafe.StringData("literal")}, //nolint:gosec // G103: intentionally testing that a .rodata pointer does not crash key derivation.
			wantA: "Bearer lit-a",
			credB: bytePtrCred{token: "lit-b", ptr: unsafe.StringData("literal")}, //nolint:gosec // G103: intentionally testing that a .rodata pointer does not crash key derivation.
			wantB: "Bearer lit-b",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cache := newRecordingCache()

			if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tc.credA, cache, "api")); got != tc.wantA {
				t.Fatalf("credA got %q, want %q", got, tc.wantA)
			}
			kA1 := cache.lastKey()

			if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tc.credB, cache, "api")); got != tc.wantB {
				t.Fatalf("credB got %q, want %q", got, tc.wantB)
			}
			kB := cache.lastKey()

			if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(tc.credA, cache, "api")); got != tc.wantA {
				t.Fatalf("credA second policy got %q, want %q", got, tc.wantA)
			}
			kA2 := cache.lastKey()

			if kA1 == kA2 || kA1 == kB || kA2 == kB {
				t.Fatalf("non-heap pointer credentials did not produce isolated keys: (%q, %q, %q)", kA1, kA2, kB)
			}
		})
	}
}
