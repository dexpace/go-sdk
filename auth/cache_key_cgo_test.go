// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

//go:build cgo

package auth

import (
	"runtime"
	"runtime/cgo"
	"testing"
	"unsafe"
)

// opaqueHandle returns v as a pointer to a struct that is incomplete in C. Go
// allows any integer in such a pointer, and some C libraries hand out integers.
func opaqueHandle(v uintptr) TokenCredential {
	var handle *cgo.Incomplete
	*(*uintptr)(unsafe.Pointer(&handle)) = v //nolint:gosec // G103: converting v to unsafe.Pointer would itself be invalid.
	return wrap(handle)
}

func TestOpaqueHandleLikeGoAddressDoesNotPanic(t *testing.T) {
	t.Parallel()

	obj := new([64]byte)
	cred := opaqueHandle(uintptr(unsafe.Pointer(obj))) //nolint:gosec // G103: any live heap or stack address will do.
	var reg idRegistry
	k1 := autoCacheKeyWithSalt(&reg, [32]byte{1}, cred, nil)
	k2 := autoCacheKeyWithSalt(&reg, [32]byte{1}, cred, nil)
	runtime.KeepAlive(obj)
	if k1 == k2 {
		t.Fatalf("a handle without a known identity reused key %q", k1)
	}
}

func TestSmallOpaqueHandleDoesNotCrash(t *testing.T) {
	t.Parallel()

	// The runtime aborts if it finds one of these values in an ordinary pointer while it
	// copies a stack. Start from every stack depth, so that some goroutine has to
	// grow its stack at each point of the derivation.
	for _, v := range []uintptr{1, 4095} {
		cred := opaqueHandle(v)
		for depth := range 256 {
			keys := make(chan [2]string)
			go atStackDepth(depth, func() {
				var reg idRegistry
				keys <- [2]string{
					autoCacheKeyWithSalt(&reg, [32]byte{1}, cred, nil),
					autoCacheKeyWithSalt(&reg, [32]byte{1}, cred, nil),
				}
			})
			if k := <-keys; k[0] == k[1] {
				t.Fatalf("handle %d without a known identity reused key %q", v, k[0])
			}
		}
	}
}

//go:noinline
func atStackDepth(n int, f func()) {
	if n == 0 {
		f()
		return
	}
	atStackDepth(n-1, f)
}
