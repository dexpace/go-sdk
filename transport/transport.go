// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

// Package transport provides the default [pipeline.Transporter] for the SDK,
// backed by the standard library's net/http client. It is the terminal stage of
// a pipeline: it performs the actual network round-trip and applies no policy
// logic of its own.
//
// # Redirect handling
//
// Redirects are followed by net/http below the pipeline. Both the default
// client and any *http.Client supplied via [WithClient] (on a shallow copy,
// never mutating the caller's client) wrap CheckRedirect to protect
// credentials:
//
//   - Once a redirect chain leaves the initial request's origin — scheme,
//     ASCII-case-folded hostname (subdomains and trailing dots are distinct
//     origins), and normalized default port (80 for http, 443 for https),
//     checked on both the request URL and the effective Host authority —
//     req.Host is cleared and only message-describing headers (Accept,
//     Accept-Encoding, Accept-Language, Cache-Control, Content-Encoding,
//     Content-Language, Content-Type, Range, User-Agent) are forwarded on that
//     hop and every subsequent hop, including a hop back to the initial origin.
//     Credentials (Authorization, Proxy-Authorization, Cookie, API-key
//     headers), Referer, and other custom headers are stripped.
//   - Any redirect from https to a non-https scheme (including multi-hop chains
//     that pass through https) is refused after any custom redirect policy runs,
//     unless that policy stops following (for example with
//     http.ErrUseLastResponse).
//   - A 307 or 308 redirect to another https origin still delivers the request
//     body; use [WithMaxRedirects](0) or [WithRedirectPolicy] to prevent
//     cross-origin body delivery.
//
// Three cases fall outside this wrapper: (1) a custom [pipeline.Transporter]
// that wraps its own *http.Client, (2) credentials added by an
// http.RoundTripper below http.Client, and (3) cookies managed by an
// http.Client.Jar — when a caller configures a Jar, net/http attaches matching
// jar cookies after CheckRedirect per RFC 6265 (only request-header Cookie
// values are stripped by this wrapper, though clearing req.Host off-origin
// prevents virtual-host cookie leakage on scheme-relative redirects).
package transport

import (
	"fmt"
	"net/http"
	"time"

	"github.com/dexpace/go-sdk/internal/redirect"
)

// Transport is a pipeline.Transporter backed by an *http.Client.
type Transport struct {
	client *http.Client
}

// Option configures a [Transport].
type Option func(*config)

type config struct {
	client        *http.Client
	roundTripper  http.RoundTripper
	timeout       time.Duration
	checkRedirect func(req *http.Request, via []*http.Request) error
}

// WithClient supplies a fully configured *http.Client. When set, it takes
// precedence over [WithTimeout], [WithRoundTripper], [WithMaxRedirects], and
// [WithRedirectPolicy].
//
// [New] operates on a shallow copy of c so the caller's *http.Client is never
// mutated, and wraps c.CheckRedirect with cross-origin header stripping and
// HTTPS-downgrade refusal. Any existing c.CheckRedirect runs after off-origin
// headers are stripped so it can restore a header from via[0].Header for a
// trusted HTTPS target or return http.ErrUseLastResponse to stop following.
func WithClient(c *http.Client) Option { return func(cfg *config) { cfg.client = c } }

// WithTimeout sets the per-request timeout on the default client. Ignored when
// [WithClient] is supplied. Prefer a per-request context deadline for
// finer-grained control.
func WithTimeout(d time.Duration) Option { return func(cfg *config) { cfg.timeout = d } }

// WithRoundTripper sets a custom http.RoundTripper (for example a tuned
// *http.Transport, or a stub in tests) on the default client. Ignored when
// [WithClient] is supplied.
func WithRoundTripper(rt http.RoundTripper) Option {
	return func(cfg *config) { cfg.roundTripper = rt }
}

// WithMaxRedirects caps how many redirects the default client follows. A value
// of 0 stops following redirects and returns the redirect response itself (this
// also prevents 307/308 redirects from delivering the request body to another
// HTTPS origin). Ignored when [WithClient] is supplied.
//
// Regardless of the cap, cross-origin redirects strip non-message headers
// (including Authorization, Cookie, Referer, and API-key headers) and
// redirects from https to a non-https scheme are refused whenever a redirect is
// followed.
func WithMaxRedirects(n int) Option {
	return func(cfg *config) {
		cfg.checkRedirect = func(_ *http.Request, via []*http.Request) error {
			if n <= 0 {
				return http.ErrUseLastResponse
			}
			if len(via) >= n {
				return fmt.Errorf("transport: stopped after %d redirects", n)
			}
			return nil
		}
	}
}

// WithRedirectPolicy sets a custom redirect policy on the default client,
// mirroring http.Client.CheckRedirect: return nil to follow,
// http.ErrUseLastResponse to stop and return the last response, or any other
// error to fail the call. Ignored when [WithClient] is supplied.
//
// The callback runs after cross-origin header stripping, so it can inspect
// req.URL and explicitly restore a header from via[0].Header for a trusted
// HTTPS target, or refuse a cross-origin 307/308 redirect before the request
// body is sent. Returning nil still cannot follow a downgrade from https to a
// non-https scheme; return http.ErrUseLastResponse to stop without error.
func WithRedirectPolicy(fn func(req *http.Request, via []*http.Request) error) Option {
	return func(cfg *config) { cfg.checkRedirect = fn }
}

// New builds a Transport. With no options it uses an *http.Client whose
// RoundTripper is cloned from http.DefaultTransport with slightly larger
// connection-pool limits suited to SDK workloads, and whose CheckRedirect
// enforces origin-scoped header stripping and HTTPS-downgrade refusal.
func New(opts ...Option) *Transport {
	var cfg config
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.client != nil {
		return &Transport{client: redirect.WrapClient(cfg.client)}
	}
	rt := cfg.roundTripper
	if rt == nil {
		rt = defaultRoundTripper()
	}
	return &Transport{client: &http.Client{
		Transport:     rt,
		Timeout:       cfg.timeout,
		CheckRedirect: redirect.WrapCheckRedirect(cfg.checkRedirect),
	}}
}

// Do performs the HTTP round-trip. It satisfies pipeline.Transporter.
func (t *Transport) Do(req *http.Request) (*http.Response, error) {
	return t.client.Do(req) //nolint:gosec // G704: this is the SDK's HTTP transport; issuing the caller's own request is its sole purpose.
}

// defaultRoundTripper clones http.DefaultTransport so global state is untouched,
// then raises the idle-connection limits that matter for SDKs talking to a
// single API host.
func defaultRoundTripper() http.RoundTripper {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return http.DefaultTransport
	}
	rt := base.Clone()
	rt.MaxIdleConns = 100
	rt.MaxIdleConnsPerHost = 100
	rt.IdleConnTimeout = 90 * time.Second
	return rt
}
