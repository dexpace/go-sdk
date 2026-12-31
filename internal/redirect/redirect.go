// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

// Package redirect hardens net/http's redirect handling against credential
// leakage and HTTPS-to-plaintext downgrades. It is shared by packages transport
// and pipeline so both default and caller-supplied *http.Client values receive
// the same protections without introducing a dependency between them.
package redirect

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// defaultMaxRedirects matches net/http's defaultCheckRedirect cap.
const defaultMaxRedirects = 10

// ErrHTTPSDowngrade is returned when a redirect chain attempts to leave HTTPS
// for a non-HTTPS scheme. Its message omits the target URL; the *url.Error that
// net/http wraps around it does not, and carries the raw Location.
var ErrHTTPSDowngrade = errors.New("redirect: refusing redirect from https to non-https")

// WrapClient returns a shallow copy of c whose CheckRedirect is wrapped with
// [WrapCheckRedirect]. The caller's *http.Client is never mutated, and later
// changes to it do not reach the copy. If c is nil, WrapClient returns nil.
func WrapClient(c *http.Client) *http.Client {
	if c == nil {
		return nil
	}
	cp := *c
	cp.CheckRedirect = WrapCheckRedirect(c.CheckRedirect)
	return &cp
}

// WrapCheckRedirect wraps a net/http CheckRedirect callback with origin-scoped
// header stripping and HTTPS downgrade refusal:
//
//  1. Once any hop in the chain leaves the initial request's origin (scheme,
//     ASCII-case-folded hostname, and normalized default port — checked on both
//     URL and effective Host), that hop and every subsequent hop — including a
//     hop back to the initial origin — is treated as foreign: req.Host is
//     cleared and every header not on a fixed allowlist is removed from req. The
//     allowlist is shorter when the redirect changed the method.
//  2. If next is non-nil it runs next, so callers can stop following (e.g.
//     http.ErrUseLastResponse) or explicitly restore a header from
//     via[0].Header (or set req.Host) for a trusted HTTPS target. The origin is
//     not compared again if next rewrites req.URL. When next is nil, net/http's
//     default 10-redirect cap is enforced; otherwise next has to bound the chain.
//  3. If any prior hop used https and req does not use https, the redirect is
//     refused with [ErrHTTPSDowngrade].
func WrapCheckRedirect(next func(*http.Request, []*http.Request) error) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) > 0 && req != nil && leftOrigin(req, via) {
			req.Host = ""
			stripOffOriginHeaders(req.Header, sameMethod(req, via[0]))
		}

		if next != nil {
			if err := next(req, via); err != nil {
				return err
			}
		} else if len(via) >= defaultMaxRedirects {
			return fmt.Errorf("stopped after %d redirects", defaultMaxRedirects)
		}

		if hasHTTPSHop(via) && (req == nil || req.URL == nil || !asciiEqualFold(req.URL.Scheme, "https")) {
			return ErrHTTPSDowngrade
		}
		return nil
	}
}

// leftOrigin reports whether the redirect chain has ever left via[0]'s origin
// (both URL origin and effective Host authority), checking every intermediate
// hop in via[1:] as well as req so a hop back to the initial origin
// (A -> B -> A) is still treated as foreign.
func leftOrigin(req *http.Request, via []*http.Request) bool {
	if len(via) == 0 || via[0] == nil || req == nil {
		return true
	}
	origin := via[0]
	for _, prev := range via[1:] {
		if !sameRequestOrigin(origin, prev) {
			return true
		}
	}
	return !sameRequestOrigin(origin, req)
}

// sameRequestOrigin reports whether a and b share both the same URL origin and
// the same effective Host authority (r.Host when set, else r.URL.Host).
func sameRequestOrigin(a, b *http.Request) bool {
	if a == nil || b == nil || !sameOrigin(a.URL, b.URL) {
		return false
	}
	return sameAuthority(a.URL.Scheme, effectiveHost(a), effectiveHost(b))
}

func effectiveHost(r *http.Request) string {
	if r.Host != "" {
		return r.Host
	}
	return r.URL.Host
}

// sameOrigin reports whether a and b share the same origin: ASCII-equal scheme,
// ASCII-case-folded hostname (without stripping trailing dots), and normalized
// default port ("443" for https, "80" for http).
func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	if a.Scheme == "" || b.Scheme == "" || !asciiEqualFold(a.Scheme, b.Scheme) {
		return false
	}
	return sameAuthority(a.Scheme, a.Host, b.Host)
}

// sameAuthority reports whether host strings aHost and bHost name the same
// authority under scheme, using ASCII case folding on the hostname (without
// stripping trailing dots) and normalized default ports ("443" for https,
// "80" for http).
func sameAuthority(scheme, aHost, bHost string) bool {
	ua := url.URL{Scheme: scheme, Host: aHost}
	ub := url.URL{Scheme: scheme, Host: bHost}
	ah, bh := ua.Hostname(), ub.Hostname()
	if ah == "" || bh == "" || !asciiEqualFold(ah, bh) {
		return false
	}
	return normalizePort(scheme, ua.Port()) == normalizePort(scheme, ub.Port())
}

func normalizePort(scheme, port string) string {
	if port != "" {
		return port
	}
	switch {
	case asciiEqualFold(scheme, "https"):
		return "443"
	case asciiEqualFold(scheme, "http"):
		return "80"
	default:
		return ""
	}
}

// asciiEqualFold reports whether a and b are equal under ASCII case folding
// only. Unlike strings.EqualFold, it never equates non-ASCII runes such as
// U+212A (Kelvin sign) or U+017F (Latin small letter long s) with ASCII letters.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func hasHTTPSHop(via []*http.Request) bool {
	for _, prev := range via {
		if prev != nil && prev.URL != nil && asciiEqualFold(prev.URL.Scheme, "https") {
			return true
		}
	}
	return false
}

// sameMethod reports whether a and b have the same method, an empty one being GET.
func sameMethod(a, b *http.Request) bool {
	return a != nil && b != nil &&
		cmp.Or(a.Method, http.MethodGet) == cmp.Or(b.Method, http.MethodGet)
}

// stripOffOriginHeaders removes from h every header that may not be forwarded to
// another origin. sameMethod says whether the redirect kept the method.
func stripOffOriginHeaders(h http.Header, sameMethod bool) {
	for k := range h {
		if describesMessage(k) || sameMethod && qualifiesRequest(k) {
			continue
		}
		delete(h, k)
	}
}

// describesMessage reports whether k says what the message is or which answer is
// wanted. Everything not listed here or in [qualifiesRequest] is dropped, so a
// credential needs no entry to be safe: cookies, Referer, trace context,
// Content-Length and custom headers included.
func describesMessage(k string) bool {
	switch http.CanonicalHeaderKey(k) {
	case "Accept",
		"Accept-Encoding",
		"Accept-Language",
		"Cache-Control",
		"Content-Encoding",
		"Content-Language",
		"Content-Type",
		"Last-Event-Id",
		"Range",
		"User-Agent":
		return true
	default:
		return false
	}
}

// qualifiesRequest reports whether k says how the receiver has to treat this
// method and body. When they are forwarded, k must be too, or the receiver does
// something else and reports success: without its precondition a guarded write
// overwrites, without If-Range a resumed download splices two versions, without
// Content-Range a part replaces the whole, without its key a retried POST is
// applied twice, and without an override a DELETE is run as a POST.
//
// When the redirect turned the request into a GET, k no longer applies: a
// precondition of the write would fail the GET, and a digest would tell something
// about a body that is not sent.
func qualifiesRequest(k string) bool {
	switch http.CanonicalHeaderKey(k) {
	case "Content-Digest",
		"Content-Disposition",
		"Content-Md5",
		"Content-Range",
		"Digest",
		"Idempotency-Key",
		"If-Match",
		"If-Modified-Since",
		"If-None-Match",
		"If-Range",
		"If-Unmodified-Since",
		"Repr-Digest",
		"X-Http-Method",
		"X-Http-Method-Override",
		"X-Idempotency-Key",
		"X-Method-Override":
		return true
	default:
		return false
	}
}
