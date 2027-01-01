// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

// Package transport provides the default
// [github.com/dexpace/go-sdk/pipeline.Transporter], backed by the standard
// library's net/http client. It is the terminal stage of a pipeline: it performs
// the actual network round-trip and, apart from guarding redirects, applies no
// policy logic of its own.
//
// # Redirect handling
//
// net/http follows redirects below the pipeline. The default client, and a copy
// of any client passed to [WithClient], guards them:
//
//   - Once a chain leaves the origin of the first request, Request.Host is
//     cleared and only two groups of headers are forwarded. Headers that describe
//     the message: Accept, Accept-Encoding, Accept-Language, Cache-Control,
//     Content-Encoding, Content-Language, Content-Type, Last-Event-ID, Range and
//     User-Agent. And, unless the redirect turned the request into a GET, headers
//     that say how the receiver has to treat it: Content-Digest,
//     Content-Disposition, Content-MD5, Content-Range, Digest, Idempotency-Key,
//     If-Match, If-Modified-Since, If-None-Match, If-Range, If-Unmodified-Since,
//     Repr-Digest, X-HTTP-Method, X-HTTP-Method-Override, X-Idempotency-Key and
//     X-Method-Override. Credentials, cookies, Referer, trace context and custom
//     headers are dropped. A hop back to the first origin counts as foreign too.
//   - A redirect from https to any other scheme is refused with
//     [ErrHTTPSDowngrade], even when the first request used http.
//
// An origin is the scheme, the host name and the port, compared for both the URL
// and the effective Host. Host names are compared with ASCII case folding only:
// a subdomain, a trailing dot, or the Unicode and Punycode spellings of one name
// are different origins.
//
// [WithRedirectPolicy], or the CheckRedirect of a client passed in, can put a
// header back for a trusted target.
//
// The guard does not cover:
//
//   - the body of a request, which a 307 or 308 still delivers to the other
//     origin; [WithMaxRedirects](0) or [WithRedirectPolicy] prevents it;
//   - a custom Transporter that wraps its own *http.Client;
//   - a credential that an http.RoundTripper adds below the client;
//   - cookies from an http.Client.Jar, which net/http adds after the guard has
//     run. They follow the rules for cookies, not origins: a cookie of the first
//     origin still reaches another port of its host and, if it has a Domain
//     attribute, the subdomains.
package transport

import (
	"fmt"
	"net/http"
	"time"

	"github.com/dexpace/go-sdk/internal/redirect"
)

// ErrHTTPSDowngrade is wrapped by the error of a request whose redirect was
// refused because it leaves https for another scheme. Match it with errors.Is.
// Calls through [github.com/dexpace/go-sdk/pipeline.Pipeline.Do] redact the URL
// in the surrounding *url.Error; calling [Transport.Do] directly outside a
// pipeline returns net/http's *url.Error with the refused Location unredacted,
// so print it with care.
var ErrHTTPSDowngrade = redirect.ErrHTTPSDowngrade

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
// [New] uses a shallow copy of c, so c is never modified and later changes to its
// fields have no effect. The copy guards redirects as described in the package
// documentation; c.CheckRedirect still runs, on the terms of
// [WithRedirectPolicy].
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

// WithMaxRedirects caps how many redirects the default client follows. As in
// net/http, n counts the requests of a chain including the first, so at most n-1
// redirects are followed and the next one is an error. A value of 0 follows none
// and returns the redirect response itself, without an error. Ignored when
// [WithClient] is supplied; [WithRedirectPolicy] and this option replace each
// other.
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
// fn replaces the default limit of 10 redirects, so it must check len(via)
// itself: one that always returns nil follows a redirect loop without end.
//
// fn runs after headers were dropped and Request.Host was cleared for a hop to
// another origin. It can put a header back from via[0].Header, or set
// Request.Host, for a target it trusts. It can also point req.URL elsewhere, but
// the headers are not checked again for that hop: on a hop that had stayed on
// the origin they still include the credentials. It cannot allow a redirect from
// https to another scheme; it can stop before it with http.ErrUseLastResponse, or
// change the scheme of req.URL to https.
func WithRedirectPolicy(fn func(req *http.Request, via []*http.Request) error) Option {
	return func(cfg *config) { cfg.checkRedirect = fn }
}

// New builds a Transport. With no options it uses an *http.Client whose
// RoundTripper is cloned from http.DefaultTransport with slightly larger
// connection-pool limits suited to SDK workloads.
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
