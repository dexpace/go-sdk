// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

//go:build unix

package auth_test

import (
	"os"
	"syscall"
	"testing"

	"github.com/dexpace/go-sdk/auth"
)

func TestBearerSharedCacheMmapPointerCredentialDoesNotCrashAndIsolates(t *testing.T) {
	t.Parallel()

	mem, err := syscall.Mmap(-1, 0, os.Getpagesize(), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		t.Fatalf("syscall.Mmap: %v", err)
	}
	t.Cleanup(func() {
		if err := syscall.Munmap(mem); err != nil {
			t.Errorf("syscall.Munmap: %v", err)
		}
	})

	cache := newRecordingCache()
	credA := bytePtrCred{token: "mmap-a", ptr: &mem[0]}
	credB := bytePtrCred{token: "mmap-b", ptr: &mem[0]}

	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(credA, cache, "api")); got != "Bearer mmap-a" {
		t.Fatalf("credA got %q, want Bearer mmap-a", got)
	}
	kA1 := cache.lastKey()

	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(credB, cache, "api")); got != "Bearer mmap-b" {
		t.Fatalf("credB got %q, want Bearer mmap-b", got)
	}
	kB := cache.lastKey()

	if got := doBearerRequest(t, auth.NewBearerTokenPolicyWithCache(credA, cache, "api")); got != "Bearer mmap-a" {
		t.Fatalf("credA second policy got %q, want Bearer mmap-a", got)
	}
	kA2 := cache.lastKey()

	if kA1 == kA2 || kA1 == kB || kA2 == kB {
		t.Fatalf("mmap pointer credentials did not produce isolated keys: (%q, %q, %q)", kA1, kA2, kB)
	}
}
