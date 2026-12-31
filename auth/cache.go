// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth

import (
	"maps"
	"sync"
	"time"
)

// minCacheSweep is the smallest number of entries at which an
// [InMemoryTokenCache] looks for expired tokens to drop.
const minCacheSweep = 64

// TokenCache stores access tokens keyed by an opaque, printable hex key.
// [BearerTokenPolicy] derives keys by hashing the scopes together with, for a
// cache passed in by the caller, the credential's identity or the identity name
// the caller gave. Raw credential values never appear in keys.
//
// There is no delete: once a credential or process is gone, its entries may
// never be read again. Implementations should evict a token once its ExpiresOn
// has passed, and must be safe for concurrent use.
type TokenCache interface {
	// Get returns the cached token for key and whether one was present.
	Get(key string) (AccessToken, bool)
	// Set stores token under key.
	Set(key string, token AccessToken)
}

// InMemoryTokenCache is a concurrency-safe in-memory [TokenCache]. It drops
// expired tokens as it grows, so a long-lived cache shared by many short-lived
// credentials stays proportional to the number of unexpired tokens. Tokens with
// a zero ExpiresOn never expire and are kept as long as the cache is.
type InMemoryTokenCache struct {
	mu      sync.Mutex
	tokens  map[string]AccessToken
	sweepAt int // entry count at which the next new key triggers a sweep
}

// NewInMemoryTokenCache returns an empty in-memory cache.
func NewInMemoryTokenCache() *InMemoryTokenCache {
	return &InMemoryTokenCache{
		tokens:  make(map[string]AccessToken),
		sweepAt: minCacheSweep,
	}
}

// Get implements [TokenCache].
func (c *InMemoryTokenCache) Get(key string) (AccessToken, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.tokens[key]
	return t, ok
}

// Set implements [TokenCache].
func (c *InMemoryTokenCache) Set(key string, token AccessToken) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.tokens[key]; !ok && len(c.tokens) >= c.sweepAt {
		c.sweep(time.Now())
	}
	c.tokens[key] = token
}

// sweep drops every token that has expired by now. Doubling the threshold from
// the number of survivors keeps the cost of Set amortized constant. The caller
// must hold c.mu.
func (c *InMemoryTokenCache) sweep(now time.Time) {
	maps.DeleteFunc(c.tokens, func(_ string, tok AccessToken) bool {
		return !tok.ExpiresOn.IsZero() && !now.Before(tok.ExpiresOn)
	})
	c.sweepAt = max(minCacheSweep, 2*len(c.tokens))
}
