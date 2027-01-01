// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth

import (
	"context"
	"math"
	"reflect"
	"runtime"
	"sync"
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

// wrapCred carries an arbitrary value as a credential, so a test can choose the
// shape that key derivation has to walk.
type wrapCred[T any] struct{ v T }

func (wrapCred[T]) GetToken(context.Context, TokenRequestOptions) (AccessToken, error) {
	return AccessToken{}, nil
}

func wrap[T any](v T) TokenCredential { return wrapCred[T]{v: v} }

type (
	zeroSized struct{}
	leftName  string
	rightName string
	blanked   struct{ _, n int }
)

var globalA, globalB gcPointerCred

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
}

func TestAutoCacheKeyUsesRandomProcessSalt(t *testing.T) {
	t.Parallel()

	salt := processSalt()
	if salt == ([32]byte{}) {
		t.Fatal("process salt was not filled with random bytes")
	}
	cred := StaticToken("secret")
	scopes := []string{"api"}
	if got, want := autoCacheKey(cred, scopes), autoCacheKeyWithSalt(&defaultIDRegistry, salt, cred, scopes); got != want {
		t.Fatalf("autoCacheKey = %q, want %q derived from the process salt", got, want)
	}
}

// TestNamedCacheKeyIsStable pins the key itself: another process has to find the
// token that this one stored, and a changed key orphans every persistent cache.
func TestNamedCacheKeyIsStable(t *testing.T) {
	t.Parallel()

	const want = "8ed466b88ba2efbedb44f98aa93e060b31ab27255c2f8a17e83d1cfc76221ffa"
	p := NewCachedBearerTokenPolicy(NewInMemoryTokenCache(), "tenant-a", StaticToken("t"), "api", "read")
	if p.key != want {
		t.Fatalf("key = %q, want %q", p.key, want)
	}
}

func TestCacheKeysFrameIdentityAndScopes(t *testing.T) {
	t.Parallel()

	cache := NewInMemoryTokenCache()
	scopeSets := [][]string{nil, {""}, {"", ""}, {"a", "b"}, {"a b"}, {"ab"}, {"ab", "c"}, {"a", "bc"}}
	auto := make(map[string][]string)
	for _, scopes := range scopeSets {
		k := NewBearerTokenPolicyWithCache(StaticToken("t"), cache, scopes...).key
		if prev, dup := auto[k]; dup {
			t.Errorf("auto key: scopes %q and %q collided", prev, scopes)
		}
		auto[k] = scopes
	}

	if namedCacheKey("a", []string{"b"}) == namedCacheKey("ab", nil) {
		t.Error("named key: identity ran into the scopes")
	}
	if namedCacheKey("ab", []string{"c"}) == namedCacheKey("a", []string{"bc"}) {
		t.Error("named key: identity ran into the first scope")
	}
}

// TestAutoCacheKeyFollowsEquality checks the property that keeps tenants apart:
// two credentials share a key only if they are equal under ==.
func TestAutoCacheKeyFollowsEquality(t *testing.T) {
	t.Parallel()

	negZero := math.Copysign(0, -1)
	n1, n2 := 1, 1
	ch1, ch2 := make(chan int), make(chan int)
	heapBytes := new([32]byte)
	fields := &struct {
		a zeroSized
		_ int64
		b zeroSized
		_ int64
	}{}
	blankSet := blanked{n: 1}
	// A literal cannot set a blank field, so write through its address (offset 0).
	*(*int)(unsafe.Pointer(&blankSet)) = 7 //nolint:gosec // G103: the only way to give a blank field a value.

	cases := []struct {
		name     string
		a, b     TokenCredential
		wantSame bool
	}{
		{"bool equal", wrap(true), wrap(true), true},
		{"bool", wrap(true), wrap(false), false},
		{"int equal", wrap(-1), wrap(-1), true},
		{"int", wrap(1), wrap(-1), false},
		{"int64 high bits", wrap(int64(1)), wrap(int64(1<<32 + 1)), false},
		{"uint equal", wrap(uint8(1)), wrap(uint8(1)), true},
		{"uint", wrap(uint8(1)), wrap(uint8(2)), false},
		{"uint64 high bits", wrap(uint64(1)), wrap(uint64(1<<32 + 1)), false},
		{"float equal", wrap(1.5), wrap(1.5), true},
		{"float", wrap(1.5), wrap(2.5), false},
		{"float negative", wrap(-1.5), wrap(-2.5), false},
		{"float32", wrap(float32(1)), wrap(float32(2)), false},
		{"float64 precision", wrap(0.1), wrap(float64(float32(0.1))), false},
		{"float negative zero", wrap(0.0), wrap(negZero), true},
		{"float NaN", wrap(math.NaN()), wrap(math.NaN()), false},
		{"complex equal", wrap(complex(1, 2)), wrap(complex(1, 2)), true},
		{"complex real part", wrap(complex(1, 2)), wrap(complex(3, 2)), false},
		{"complex imaginary part", wrap(complex(1, 2)), wrap(complex(1, 3)), false},
		{"complex negative zero", wrap(complex(0, 0)), wrap(complex(negZero, negZero)), true},
		{"string equal", wrap("x"), wrap("x"), true},
		{"string", wrap("x"), wrap("y"), false},
		{"array equal", wrap([2]int{1, 2}), wrap([2]int{1, 2}), true},
		{"array first element", wrap([2]int{1, 2}), wrap([2]int{3, 2}), false},
		{"array last element", wrap([2]int{1, 2}), wrap([2]int{1, 3}), false},
		// These spell out the encoding between two elements (type ID 3, tagString,
		// then a length), so only the first length tells them apart.
		{
			"array element boundaries",
			wrap([2]string{"a\x00\x00\x00\x00\x00\x00\x00\x03\x06b", "c"}),
			wrap([2]string{"a", "b\x00\x00\x00\x00\x00\x00\x00\x03\x06c"}),
			false,
		},
		{"struct blank field ignored", wrap(blanked{n: 1}), wrap(blankSet), true},
		{"struct", wrap(blanked{n: 1}), wrap(blanked{n: 2}), false},
		{"struct first field", wrap(struct{ ID, Secret string }{"a", "s"}), wrap(struct{ ID, Secret string }{"b", "s"}), false},
		{"struct last field", wrap(struct{ ID, Secret string }{"a", "s"}), wrap(struct{ ID, Secret string }{"a", "t"}), false},
		{"struct embedded field", makeLocalCredA("x"), makeLocalCredA("y"), false},
		{"types with the same underlying value", wrap(leftName("x")), wrap(rightName("x")), false},

		{"pointer equal", wrap(&n1), wrap(&n1), true},
		{"pointer to equal values", wrap(&n1), wrap(&n2), false},
		{"pointer nil", wrap[*int](nil), wrap[*int](nil), true},
		{"pointer nil and not", wrap[*int](nil), wrap(&n1), false},
		{"pointer nil of distinct types", wrap[*int](nil), wrap[*uint](nil), false},
		{"pointer to global", wrap(&globalA), wrap(&globalA), true},
		{"pointer to distinct globals", wrap(&globalA), wrap(&globalB), false},
		{"pointer to zero-sized value", wrap(&zeroSized{}), wrap(&zeroSized{}), true},
		{"pointer to zero-sized value and nil", wrap(&zeroSized{}), wrap[*zeroSized](nil), false},
		{"pointer to zero-sized field equal", wrap(&fields.a), wrap(&fields.a), true},
		// cgo represents a pointer to an opaque C struct this way.
		{"pointer to distinct zero-sized fields", wrap(&fields.a), wrap(&fields.b), false},
		{"pointer outside the heap and in it", wrap(unsafe.StringData("literal")), wrap(&heapBytes[0]), false}, //nolint:gosec // G103: a pointer to read-only data.
		{"chan equal", wrap(ch1), wrap(ch1), true},
		{"chan", wrap(ch1), wrap(ch2), false},
		{"chan nil", wrap[chan int](nil), wrap[chan int](nil), true},
		{"chan nil and not", wrap[chan int](nil), wrap(ch1), false},

		{"interface equal", wrap[any](1), wrap[any](1), true},
		{"interface value", wrap[any](1), wrap[any](2), false},
		{"interface dynamic type", wrap[any](1), wrap[any](int64(1)), false},
		{"interface nil", wrap[any](nil), wrap[any](nil), true},
		{"interface nil and not", wrap[any](nil), wrap[any](0), false},

		// No safe identity: always a fresh key, even for the same credential.
		{"nil credential", nil, nil, false},
		{"unsafe.Pointer", wrap(unsafe.Pointer(&n1)), wrap(unsafe.Pointer(&n1)), false}, //nolint:gosec // G103: must not crash key derivation.
		{"unsafe.Pointer nil", wrap[unsafe.Pointer](nil), wrap[unsafe.Pointer](nil), true},
		{"func", wrap(func() {}), wrap(func() {}), false},
		{"slice", wrap([]string{"x"}), wrap([]string{"x"}), false},
		{"map", wrap(map[string]int(nil)), wrap(map[string]int(nil)), false},
		{"interface holding a slice", wrap[any]([]string{"x"}), wrap[any]([]string{"x"}), false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var reg idRegistry
			salt := [32]byte{1}
			keyA := autoCacheKeyWithSalt(&reg, salt, tc.a, []string{"api"})
			keyB := autoCacheKeyWithSalt(&reg, salt, tc.b, []string{"api"})
			if got := keyA == keyB; got != tc.wantSame {
				t.Errorf("same key = %v, want %v", got, tc.wantSame)
			}
		})
	}
}

func TestAutoCacheKeyConcurrentFirstUse(t *testing.T) {
	t.Parallel()

	const workers = 8
	for range 200 {
		var (
			reg  idRegistry
			wg   sync.WaitGroup
			keys [workers]string
		)
		cred := &gcPointerCred{token: "shared"}
		for i := range workers {
			wg.Go(func() {
				keys[i] = autoCacheKeyWithSalt(&reg, [32]byte{1}, cred, []string{"api"})
			})
		}
		wg.Wait()
		for _, k := range keys {
			if k != keys[0] {
				t.Fatalf("one credential got two keys on concurrent first use: %q and %q", keys[0], k)
			}
		}
		if got := reg.ptrCount(); got != 1 {
			t.Fatalf("ptrCount = %d, want 1", got)
		}
		runtime.KeepAlive(cred)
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
