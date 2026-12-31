// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth_test

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/dexpace/go-sdk/auth"
)

func TestInMemoryTokenCacheGetSet(t *testing.T) {
	t.Parallel()

	c := auth.NewInMemoryTokenCache()
	if _, ok := c.Get("k"); ok {
		t.Fatal("missing key should report not found")
	}
	c.Set("k", auth.AccessToken{Token: "t"})
	got, ok := c.Get("k")
	if !ok || got.Token != "t" {
		t.Fatalf("Get = (%v, %v), want token t / true", got, ok)
	}
	c.Set("k", auth.AccessToken{Token: "refreshed"})
	if got, _ := c.Get("k"); got.Token != "refreshed" {
		t.Fatalf("Get after a second Set = %q, want refreshed", got.Token)
	}
}

func TestInMemoryTokenCacheConcurrent(t *testing.T) {
	t.Parallel()

	c := auth.NewInMemoryTokenCache()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.Set("k", auth.AccessToken{Token: "t"})
			_, _ = c.Get("k")
		}()
	}
	wg.Wait()
}

func TestInMemoryTokenCacheKeysAreIsolated(t *testing.T) {
	t.Parallel()

	c := auth.NewInMemoryTokenCache()
	c.Set("a", auth.AccessToken{Token: "ta"})
	c.Set("a b", auth.AccessToken{Token: "tab"})

	if got, ok := c.Get("a"); !ok || got.Token != "ta" {
		t.Fatalf("Get(\"a\") = (%v, %v), want ta/true", got, ok)
	}
	if got, ok := c.Get("a b"); !ok || got.Token != "tab" {
		t.Fatalf("Get(\"a b\") = (%v, %v), want tab/true", got, ok)
	}
	if _, ok := c.Get("b"); ok {
		t.Fatal("Get(\"b\") should be a miss (distinct key)")
	}
}

func TestInMemoryTokenCacheDropsExpiredTokensAsItGrows(t *testing.T) {
	t.Parallel()

	const churned = 10_000
	c := auth.NewInMemoryTokenCache()
	c.Set("live", auth.AccessToken{Token: "live", ExpiresOn: time.Now().Add(time.Hour)})
	c.Set("eternal", auth.AccessToken{Token: "eternal"})
	expired := time.Now().Add(-time.Second)
	for i := range churned {
		c.Set(strconv.Itoa(i), auth.AccessToken{Token: "old", ExpiresOn: expired})
	}

	kept := 0
	for i := range churned {
		if _, ok := c.Get(strconv.Itoa(i)); ok {
			kept++
		}
	}
	if kept > 100 {
		t.Errorf("cache kept %d of %d expired tokens, want at most 100", kept, churned)
	}
	for _, key := range []string{"live", "eternal"} {
		if got, ok := c.Get(key); !ok || got.Token != key {
			t.Errorf("Get(%q) = (%v, %v), want the unexpired token to survive", key, got, ok)
		}
	}
}

func TestInMemoryTokenCacheKeepsEveryUnexpiredToken(t *testing.T) {
	t.Parallel()

	const n = 1_000
	c := auth.NewInMemoryTokenCache()
	exp := time.Now().Add(time.Hour)
	for i := range n {
		c.Set(strconv.Itoa(i), auth.AccessToken{Token: strconv.Itoa(i), ExpiresOn: exp})
	}
	for i := range n {
		if got, ok := c.Get(strconv.Itoa(i)); !ok || got.Token != strconv.Itoa(i) {
			t.Fatalf("Get(%d) = (%v, %v), want token %d", i, got, ok, i)
		}
	}
}
