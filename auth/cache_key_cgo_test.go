// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

//go:build cgo

package auth

import (
	"runtime/cgo"
	"testing"
	"unsafe"
)

// TestSmallOpaqueHandleDoesNotCrash covers a C library that hands out small
// integers as pointers to an opaque struct. Go allows that for a type that is
// incomplete in C, but aborts the process if it finds such a value in an ordinary
// pointer while it copies a stack.
func TestSmallOpaqueHandleDoesNotCrash(t *testing.T) {
	t.Parallel()

	var handle *cgo.Incomplete
	*(*uintptr)(unsafe.Pointer(&handle)) = 1 //nolint:gosec // G103: converting 1 to unsafe.Pointer would itself be invalid.
	cred := wrap(handle)

	// Start from every stack depth, so that some goroutine has to grow its stack
	// at each point of the derivation.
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
			t.Fatalf("a handle without a known identity reused key %q", k[0])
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
