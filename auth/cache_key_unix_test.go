// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

//go:build unix

package auth

import (
	"os"
	"syscall"
	"testing"
)

func TestMmapPointerCredentialDoesNotCrashAndIsolates(t *testing.T) {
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

	var reg idRegistry
	salt := [32]byte{8}

	credA := bytePtrCred{token: "mmap-a", ptr: &mem[0]}
	credB := bytePtrCred{token: "mmap-b", ptr: &mem[0]}
	credOffset := bytePtrCred{token: "mmap-a", ptr: &mem[1]}

	kA1 := autoCacheKeyWithSalt(&reg, salt, credA, []string{"api"})
	kA2 := autoCacheKeyWithSalt(&reg, salt, credA, []string{"api"})
	kB := autoCacheKeyWithSalt(&reg, salt, credB, []string{"api"})
	kOffset := autoCacheKeyWithSalt(&reg, salt, credOffset, []string{"api"})

	if kA1 == "" || kA2 == "" || kB == "" || kOffset == "" {
		t.Fatalf("expected non-empty keys, got (%q, %q, %q, %q)", kA1, kA2, kB, kOffset)
	}
	if kA1 == kA2 || kA1 == kB || kA1 == kOffset || kB == kOffset {
		t.Fatalf("mmap pointer credentials did not produce isolated keys: (%q, %q, %q, %q)", kA1, kA2, kB, kOffset)
	}
	if got := reg.ptrCount(); got != 0 {
		t.Fatalf("ptrCount = %d, want 0 for non-Go mmap pointers", got)
	}
}
