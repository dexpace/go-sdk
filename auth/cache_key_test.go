// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth

import (
	"context"
	"reflect"
	"runtime"
	"testing"
	"time"
	"unsafe"
	"weak"
)

type gcPointerCred struct {
	token string
	_     [32]byte // exceeds tiny-allocator threshold so GC collects deterministically
}

func (c *gcPointerCred) GetToken(context.Context, TokenRequestOptions) (AccessToken, error) {
	return AccessToken{Token: c.token}, nil
}

type gcChanCred struct {
	ch chan struct{}
}

func (gcChanCred) GetToken(context.Context, TokenRequestOptions) (AccessToken, error) {
	return AccessToken{Token: "chan"}, nil
}

type reflectTypeCred struct {
	token string
	typ   reflect.Type
}

func (c reflectTypeCred) GetToken(context.Context, TokenRequestOptions) (AccessToken, error) {
	return AccessToken{Token: c.token}, nil
}

type reflectValueCred struct {
	token string
	val   reflect.Value
}

func (c reflectValueCred) GetToken(context.Context, TokenRequestOptions) (AccessToken, error) {
	return AccessToken{Token: c.token}, nil
}

type bytePtrCred struct {
	token string
	ptr   *byte
}

func (c bytePtrCred) GetToken(context.Context, TokenRequestOptions) (AccessToken, error) {
	return AccessToken{Token: c.token}, nil
}

func waitUntil(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		runtime.Gosched()
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal(msg)
}

func TestAutoCacheKeyDiffersAcrossProcessSalts(t *testing.T) {
	t.Parallel()

	var reg idRegistry
	saltA := [32]byte{1}
	saltB := [32]byte{2}

	ptrCred := &gcPointerCred{token: "secret"}
	for _, tc := range []struct {
		name string
		cred TokenCredential
	}{
		{name: "value", cred: StaticToken("secret")},
		{name: "pointer", cred: ptrCred},
	} {
		kA := autoCacheKeyWithSalt(&reg, saltA, tc.cred, []string{"api"})
		kB := autoCacheKeyWithSalt(&reg, saltB, tc.cred, []string{"api"})
		if kA == kB {
			t.Errorf("%s: different process salts produced identical key %q", tc.name, kA)
		}
		kA2 := autoCacheKeyWithSalt(&reg, saltA, tc.cred, []string{"api"})
		if kA != kA2 {
			t.Errorf("%s: same salt produced inconsistent keys %q != %q", tc.name, kA, kA2)
		}
	}

	// Named keys are deterministic regardless of process salt.
	if n1, n2 := namedCacheKey("tenant-a", []string{"api"}), namedCacheKey("tenant-a", []string{"api"}); n1 != n2 {
		t.Fatalf("namedCacheKey not deterministic: %q != %q", n1, n2)
	}
}

func TestNilCredentialProducesUniqueKeysWithoutPanic(t *testing.T) {
	t.Parallel()

	var reg idRegistry
	salt := [32]byte{9}
	k1 := autoCacheKeyWithSalt(&reg, salt, nil, []string{"api"})
	k2 := autoCacheKeyWithSalt(&reg, salt, nil, []string{"api"})
	if k1 == k2 {
		t.Fatalf("nil credential reused key %q", k1)
	}
	if reg.ptrCount() != 0 {
		t.Fatalf("ptrCount = %d, want 0", reg.ptrCount())
	}
}

func TestPointerCredentialIsCollectedAndCleanedUp(t *testing.T) {
	t.Parallel()

	var reg idRegistry
	salt := [32]byte{3}

	// Scope the credential and policy so both become unreachable after returning
	// only a weak reference to the credential.
	makeAndDrop := func() weak.Pointer[gcPointerCred] {
		cred := &gcPointerCred{token: "ephemeral"}
		wp := weak.Make(cred)
		_ = autoCacheKeyWithSalt(&reg, salt, cred, []string{"api"})
		if got := reg.ptrCount(); got != 1 {
			t.Fatalf("ptrCount while live = %d, want 1", got)
		}
		runtime.KeepAlive(cred)
		return wp
	}

	wp := makeAndDrop()
	waitUntil(t, func() bool {
		return wp.Value() == nil && reg.ptrCount() == 0
	}, "dropped pointer credential was not collected or ID table entry was not cleaned up")
}

func TestPointerCredentialKeptAliveThroughPublicConstructorIsCollected(t *testing.T) {
	t.Parallel()

	cache := NewInMemoryTokenCache()
	makeAndDrop := func() weak.Pointer[gcPointerCred] {
		cred := &gcPointerCred{token: "public-ephemeral"}
		wp := weak.Make(cred)
		_ = NewBearerTokenPolicyWithCache(cred, cache, "api")
		return wp
	}

	wp := makeAndDrop()
	waitUntil(t, func() bool {
		return wp.Value() == nil
	}, "pointer credential passed to NewBearerTokenPolicyWithCache was kept alive")
}

func TestChanCredentialIsCollectedAndCleanedUp(t *testing.T) {
	t.Parallel()

	var reg idRegistry
	salt := [32]byte{4}

	makeAndDrop := func() {
		cred := gcChanCred{ch: make(chan struct{})}
		_ = autoCacheKeyWithSalt(&reg, salt, cred, []string{"api"})
		if got := reg.ptrCount(); got != 1 {
			t.Fatalf("ptrCount while live = %d, want 1", got)
		}
		runtime.KeepAlive(cred)
	}

	makeAndDrop()
	waitUntil(t, func() bool {
		return reg.ptrCount() == 0
	}, "dropped channel credential ID table entry was not cleaned up")
}

func makeLocalCredA(tok string) TokenCredential {
	type localCred struct{ StaticToken }
	return localCred{StaticToken(tok)}
}

func makeLocalCredB(tok string) TokenCredential {
	type localCred struct{ StaticToken }
	return localCred{StaticToken(tok)}
}

func TestDistinctLocalTypesWithSameNameAreIsolated(t *testing.T) {
	t.Parallel()

	var reg idRegistry
	salt := [32]byte{5}

	kA := autoCacheKeyWithSalt(&reg, salt, makeLocalCredA("same"), []string{"api"})
	kB := autoCacheKeyWithSalt(&reg, salt, makeLocalCredB("same"), []string{"api"})
	if kA == kB {
		t.Fatalf("distinct local types with identical name collided: %q", kA)
	}
	if kA2 := autoCacheKeyWithSalt(&reg, salt, makeLocalCredA("same"), []string{"api"}); kA != kA2 {
		t.Fatalf("same local type produced inconsistent keys: %q != %q", kA, kA2)
	}
}

func TestPointerIDCleanupUnderChurn(t *testing.T) {
	t.Parallel()

	var reg idRegistry
	salt := [32]byte{6}

	// Allocate and drop many short-lived pointer credentials across batches so
	// heap addresses are reused; every key must remain unique and the table must
	// drain back to zero once all credentials are unreachable.
	seen := make(map[string]struct{}, 200)
	for range 4 {
		func() {
			for range 50 {
				cred := &gcPointerCred{token: "churn"}
				k := autoCacheKeyWithSalt(&reg, salt, cred, []string{"api"})
				if _, dup := seen[k]; dup {
					t.Fatalf("address reuse produced duplicate key %q", k)
				}
				seen[k] = struct{}{}
			}
		}()
		runtime.GC()
	}

	waitUntil(t, func() bool {
		return reg.ptrCount() == 0
	}, "ID registry retained entries after churned pointer credentials were collected")
}

func TestNonHeapPointerCredentialsDoNotCrashAndIsolate(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		credA TokenCredential
		credB TokenCredential
	}{
		{
			name:  "reflect.Type in .rodata",
			credA: reflectTypeCred{token: "type-a", typ: reflect.TypeFor[int]()},
			credB: reflectTypeCred{token: "type-b", typ: reflect.TypeFor[string]()},
		},
		{
			name:  "reflect.Value in .rodata",
			credA: reflectValueCred{token: "val-a", val: reflect.ValueOf("hello")},
			credB: reflectValueCred{token: "val-b", val: reflect.ValueOf((*int)(nil))},
		},
		{
			name:  "unsafe.StringData literal in .rodata",
			credA: bytePtrCred{token: "lit-a", ptr: unsafe.StringData("literal")}, //nolint:gosec // G103: intentionally testing that a .rodata pointer does not crash key derivation.
			credB: bytePtrCred{token: "lit-b", ptr: unsafe.StringData("literal")}, //nolint:gosec // G103: intentionally testing that a .rodata pointer does not crash key derivation.
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var reg idRegistry
			salt := [32]byte{7}

			kA1 := autoCacheKeyWithSalt(&reg, salt, tc.credA, []string{"api"})
			kA2 := autoCacheKeyWithSalt(&reg, salt, tc.credA, []string{"api"})
			kB := autoCacheKeyWithSalt(&reg, salt, tc.credB, []string{"api"})

			if kA1 == "" || kA2 == "" || kB == "" {
				t.Fatalf("expected non-empty keys, got (%q, %q, %q)", kA1, kA2, kB)
			}
			if kA1 == kA2 {
				t.Fatalf("non-heap pointer credential reused key %q", kA1)
			}
			if kA1 == kB || kA2 == kB {
				t.Fatalf("distinct non-heap pointer credentials collided: (%q, %q, %q)", kA1, kA2, kB)
			}
			if got := reg.ptrCount(); got != 0 {
				t.Fatalf("ptrCount = %d, want 0 for non-heap/non-data pointers", got)
			}
		})
	}
}
