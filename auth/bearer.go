// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dexpace/go-sdk/header"
	"github.com/dexpace/go-sdk/internal/redacterr"
	"github.com/dexpace/go-sdk/pipeline"
)

// expiryWindow is how long before actual expiry a cached token is treated as
// stale, so a refresh happens before in-flight requests can start failing.
const expiryWindow = 5 * time.Minute

// ErrInsecureTransport is returned when credentials would be sent over a
// non-HTTPS connection. Sending credentials in clear text is refused to avoid
// leaking them.
var ErrInsecureTransport = errors.New("auth: refusing to send credentials over an insecure (non-HTTPS) connection")

// BearerTokenPolicy attaches an "Authorization: Bearer <token>" header to every
// request, fetching the token from a [TokenCredential] and storing it in a
// [TokenCache]. The cached token is refreshed once it is within five minutes of
// expiry. Any *url.Error URL returned by [TokenCredential.GetToken] is redacted
// (default-deny) before the error is wrapped and returned.
//
// The policy requires HTTPS and returns [ErrInsecureTransport] otherwise. It
// implements pipeline.Policy and is safe for concurrent use.
type BearerTokenPolicy struct {
	cred  TokenCredential
	scope []string
	key   string
	cache TokenCache

	mu sync.Mutex
}

// NewBearerTokenPolicy returns a policy that authenticates requests using cred
// for the given scopes, caching the token in a private in-memory cache.
func NewBearerTokenPolicy(cred TokenCredential, scopes ...string) *BearerTokenPolicy {
	return &BearerTokenPolicy{
		cred:  cred,
		scope: slices.Clone(scopes),
		key:   privateCacheKey,
		cache: NewInMemoryTokenCache(),
	}
}

// NewBearerTokenPolicyWithCache is like [NewBearerTokenPolicy] but stores tokens
// in cache, which may be shared across policies so multiple clients reuse a
// cached token.
//
// The cache key combines the scopes with an automatically derived identity of
// cred salted per process, so policies sharing a cache reuse a token only when
// constructed with the same credential in the same process and never mix tokens
// across different credentials or across processes. Raw credential values never
// appear in cache keys.
//
// Credentials are the same when they are equal under ==. Two pointers to equal
// contents are different credentials, unless they point to a zero-sized type. A
// credential that is nil, that cannot be compared (a function, or a struct
// containing slices or maps), or that holds an unsafe.Pointer or a pointer to
// memory not managed by Go is given a fresh key per policy, so its tokens are
// never shared with another policy. To benefit from a shared cache, construct
// one credential, typically a pointer, and pass it to every policy.
//
// Because auto-derived keys change on every process start, an external or
// on-disk cache populated by this constructor is read only by the process that
// wrote it. Use [NewCachedBearerTokenPolicy] with an explicit identity name when
// cached tokens must be shared across processes or restarts.
//
// Each policy serializes its own refresh; when the cached token is stale, two
// policies sharing a cache may refresh independently (last write wins).
// Cross-policy single-flight is not performed.
func NewBearerTokenPolicyWithCache(cred TokenCredential, cache TokenCache, scopes ...string) *BearerTokenPolicy {
	return &BearerTokenPolicy{
		cred:  cred,
		scope: slices.Clone(scopes),
		key:   autoCacheKey(cred, scopes),
		cache: cache,
	}
}

// NewCachedBearerTokenPolicy returns a policy that stores tokens in cache under
// a deterministic key derived from identity and scopes, allowing tokens to be
// shared across processes or restarts when using an external or on-disk
// [TokenCache].
//
// Callers must pass distinct identity values for distinct principals or tenants;
// policies constructed with the same identity and scopes share cached tokens.
// Named keys live in a separate domain from keys produced by
// [NewBearerTokenPolicyWithCache] and cannot collide with them.
//
// A cached token is used until it nears expiry, even if cred has changed since it
// was stored. A token with a zero ExpiresOn is therefore never replaced; use a new
// identity when rotating a credential that returns such tokens, for example a
// [StaticToken].
//
// To install the policy in a dexpace.Client, pass it to dexpace.WithPolicyBefore
// with pipeline.StageAuth in place of dexpace.WithCredential.
//
// NewCachedBearerTokenPolicy panics if cache is nil, identity is empty, or cred
// is nil, which are programming errors.
func NewCachedBearerTokenPolicy(cache TokenCache, identity string, cred TokenCredential, scopes ...string) *BearerTokenPolicy {
	if cache == nil {
		panic("auth: NewCachedBearerTokenPolicy requires a non-nil TokenCache")
	}
	if identity == "" {
		panic("auth: NewCachedBearerTokenPolicy requires a non-empty identity")
	}
	if cred == nil {
		panic("auth: NewCachedBearerTokenPolicy requires a non-nil TokenCredential")
	}
	return &BearerTokenPolicy{
		cred:  cred,
		scope: slices.Clone(scopes),
		key:   namedCacheKey(identity, scopes),
		cache: cache,
	}
}

// Do implements pipeline.Policy.
func (p *BearerTokenPolicy) Do(req *pipeline.Request) (*http.Response, error) {
	raw := req.Raw()
	if raw.URL == nil || raw.URL.Scheme != "https" {
		return nil, ErrInsecureTransport
	}
	token, err := p.token(req)
	if err != nil {
		return nil, err
	}
	raw.Header.Set(header.Authorization, "Bearer "+token)
	return req.Next()
}

// token returns a cached token when fresh, otherwise acquires a new one. The lock
// is held across the credential call so concurrent requests share a single
// refresh rather than stampeding the token endpoint.
func (p *BearerTokenPolicy) token(req *pipeline.Request) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if tok, ok := p.cache.Get(p.key); ok && fresh(tok) {
		return tok.Token, nil
	}
	tok, err := p.cred.GetToken(req.Raw().Context(), TokenRequestOptions{Scopes: p.scope})
	if err != nil {
		return "", fmt.Errorf("auth: acquire token: %w", redacterr.Error(err))
	}
	p.cache.Set(p.key, tok)
	return tok.Token, nil
}

// fresh reports whether tok is present and not near expiry. A zero ExpiresOn means
// the token never expires.
func fresh(tok AccessToken) bool {
	if tok.Token == "" {
		return false
	}
	if tok.ExpiresOn.IsZero() {
		return true
	}
	return time.Until(tok.ExpiresOn) > expiryWindow
}
