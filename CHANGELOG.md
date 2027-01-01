# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- `auth.NewCachedBearerTokenPolicy(cache, identity, cred, scopes...)` for
  bearer-token caching with an explicit, deterministic identity key that can be
  shared across processes or restarts (such as disk or Redis caches). Panics if
  `cache` is nil, `identity` is empty, or `cred` is nil.

### Security

- `auth.NewBearerTokenPolicyWithCache` and `dexpace.WithTokenCache` no longer
  share cached tokens between clients constructed with different credentials and
  the same scopes. Cache keys are now hex-encoded hashes combining length-prefixed
  scopes with a per-process salted credential identity (never embedding raw
  credential values in keys and never keeping dropped pointer credentials alive).
  Credentials are the same when they are equal under `==`: clients that each construct
  their own pointer, or that use a function or a struct with slices or maps as the
  credential, now each request their own token.
  Because auto-derived keys are salted per process, an external or on-disk
  `TokenCache` written via `WithTokenCache` or `NewBearerTokenPolicyWithCache`
  is read only by the process that wrote it; use
  `auth.NewCachedBearerTokenPolicy` with an explicit identity name when cached
  tokens must outlive the process.
- `transport`, `pipeline`: redirects no longer carry credentials to another origin or to
  plaintext. This applies to the default client and to any `*http.Client` passed to
  `transport.WithClient`, `pipeline.New` or `dexpace.WithTransport`.
  - Once a redirect chain leaves the origin of the first request (scheme, host name or
    port, for the URL and for `Host`), `Host` is cleared and only headers that describe
    the message, or say how the receiver has to treat it, are forwarded. The package
    documentation of `transport` lists them. Credentials, cookies, `Referer`, trace
    context and custom headers are dropped, also on a hop back to the first origin.
  - A redirect from `https` to another scheme is refused with the new
    `transport.ErrHTTPSDowngrade`.
  - An API that redirects to a subdomain and expects a credential or a custom header there
    needs a `transport.WithRedirectPolicy` (or `CheckRedirect`) that puts it back.
  - Not covered: the body of a 307 or 308 redirect, a custom `pipeline.Transporter` that
    wraps its own `*http.Client`, credentials added by an `http.RoundTripper`, and cookies
    from an `http.Client.Jar`.
- `webhook`: `NewVerifier` panics when `secret` is empty or holds only zero bytes, like a
  buffer that was never filled. Until now a verifier built from an unset setting accepted
  signatures made with an empty key, which anyone can compute.
  - `NewVerifier` copies `secret`, so changing or clearing the slice afterwards has no
    effect on verification.
  - A zero-value `Verifier` rejects every signature with `ErrSignatureMismatch`. It used
    to accept signatures made with an empty key.
- `webhook`: `VerifyTimestamp` rejects a timestamp more than about 292 years ahead of `now`
  with `ErrTimestampOutsideTolerance`. An overflow let it pass the check, so a receiver
  that read a sender's Unix milliseconds as seconds had no replay protection.
  - Such a receiver now rejects every webhook from that sender. Compare
    `time.UnixMilli(ms)` with the current time instead, and pass the signed
    `"<ms>.<body>"` to `Verify`.

### Changed

- `auth.TokenCache` keys are opaque digests instead of the space-joined scopes. Code that
  seeds, reads or clears entries by scope no longer matches them. Entries that an earlier
  version stored in an external cache are never read again and can be deleted.
- `auth.InMemoryTokenCache` drops expired tokens as it grows, so it does not keep one entry
  for every credential it has seen. Tokens without an expiry are still kept.
- `transport`, `pipeline`: an `*http.Client` is copied when it is passed in. It is never
  modified, and changes made to its fields afterwards have no effect.
- `pipeline`: `Pipeline.Do` no longer mutates the caller's `*http.Request` (`Header`, `URL`,
  `Body`, `TransferEncoding`, and other fields stay as passed, and a nil `Header` is accepted).
  `Request.Next` hands every downstream policy and retry attempt an isolated copy of the
  request and its pipeline values, while sharing `Trailer` so streaming callers can still
  populate trailers while reading the request body.
  - Re-sending the same failed `*http.Request` object now receives a new `Idempotency-Key`
    instead of reusing the previous call's key by accident; set `Idempotency-Key` on the
    request yourself when manual re-sends must share a key.
- `pipeline`: calling `Request.Next` more than once now automatically closes the previous
  response's `Body` (even if rewinding fails) and rewinds the request body unless
  `Request.RewindBody` was already called since the previous `Next`. Policies that close a
  response body themselves before calling `Next` again should set `resp.Body = nil` (as
  `retry.Policy` now does) so the body is not closed twice; `auth.DigestAuthPolicy` now relies
  on `Request.Next` to close the 401 response body once.

### Fixed

- `pipeline`: `Pipeline.Do` now always closes `req.Body` before returning (matching
  `http.Client.Do`), including on zero-value pipelines, policy short-circuits, policy errors
  before the transport is reached, and rewound bodies that never reach the transport, without
  double-closing bodies handed to the transport.
- `pipeline`, `retry`, `auth`: retry attempts no longer share request headers or pipeline
  values, so retries stamp a fresh `Date` header, inject each attempt's own W3C `traceparent`,
  advance Digest authentication's nonce count (`nc`), avoid duplicating `http.Client.Jar`
  cookies, and do not re-send a POST with multiple distinct idempotency keys if `idempotency`
  is placed inside `retry`.
- `pipeline`: `Request.Next` now turns a `(nil, nil)` return from a policy or `Transporter`
  into an error naming its concrete type, and replaces a nil `resp.Body` with `http.NoBody`.
- `retry`: a redirect refused by `http.Client.CheckRedirect` is no longer retried. A
  redirect loop sends 10 requests instead of 40.

## [0.1.0] - 2026-06-16

First release of the dexpace Go SDK: a transport-agnostic HTTP-client toolkit
built on `net/http`, with zero third-party runtime dependencies. Requests and
responses are standard `*http.Request` / `*http.Response` values, and the
transport seam is satisfied by `*http.Client`.

### Added

#### Pipeline and client

- A composable policy pipeline (`pipeline`) that runs an ordered chain of
  policies over an `*http.Request` and terminates in a transport. Policies can
  inspect or mutate a request, continue the chain, or short-circuit, and can
  replay the request body across attempts.
- A default `net/http`-backed transport (`transport`) that terminates a
  pipeline, cloned from `http.DefaultTransport` with larger idle-connection
  limits.
- An umbrella `Client` configured through functional options, wiring the default
  policy stack with sensible ordering.

#### Resilience

- Retry policy (`retry`) with exponential backoff and full jitter, support for
  the `Retry-After` header, and automatic request-body rewind so retried
  requests resend their payload.
- Idempotency-key stamping (`idempotency`) that adds an `Idempotency-Key` header
  to POST requests by default, and can be disabled per client.

#### Authentication

All credential policies require an HTTPS transport and refuse to attach
credentials over plaintext.

- Bearer-token authentication (`auth`) driven by a pluggable `TokenCredential`,
  with a token cache that can be shared across clients.
- HTTP Basic authentication.
- API-key authentication via a configurable header.
- HTTP Digest authentication (RFC 7616, MD5/SHA-256, `qop=auth`).

#### Errors, logging, and observability

- An opt-in typed error model (`httperr`): a `ResponseError` for non-success
  responses (buffering and rewinding the response body) and a `TransportError`
  for transport failures.
- Structured request/response logging (`logging`) via `log/slog`.
- Vendor-neutral tracing and metrics SPIs (`instrumentation`) with no-op
  defaults, plus tracing and metrics policies. The tracing policy emits a span
  per request and injects a W3C `traceparent` header; the metrics policy records
  request duration and in-flight requests.
- Default-deny URL redaction (`redact`) shared by logs, traces, and errors:
  userinfo is stripped and query values are redacted unless explicitly
  allowlisted.

#### Value types and helpers

- Immutable media-type value (`mediatype`) with parsing and common constants.
- Canonical HTTP header-name constants (`header`).
- Conditional- and range-request value types (`conditions`): ETag, Range, and
  Conditions.
- A serialization seam (`serde`) with a JSON default and a `Tristate` type for
  distinguishing absent, null, and present fields in PATCH payloads.
- A layered settings resolver (`config`) that sources values from explicit
  overrides, then `DEXPACE_*` environment variables, then defaults.

#### Streaming and bodies

- Server-Sent Events (`sse`): a WHATWG-compliant `text/event-stream` parser, a
  reconnecting stream that replays `Last-Event-ID` after an interruption, and
  `Client.EventStream` to run a stream through the pipeline.
- JSON Lines / NDJSON streaming decoder (`jsonl`) exposed as a generic
  `iter.Seq2`.
- Multipart `multipart/form-data` request-body builder (`formdata`) with
  replayable bodies and file uploads.
- Generic pagination (`pagination`) as `iter.Seq2` range-over-func iterators,
  with cursor/token, page-number, and RFC 8288 Link-header strategies and a
  page cap.

#### Webhooks

- Inbound webhook signature verification (`webhook`): constant-time HMAC-SHA256
  comparison with a configurable timestamp-tolerance window for replay
  protection.

### Requirements

- Go 1.26 or newer.
- Zero third-party runtime dependencies; only the standard library is imported
  by non-test code.

[Unreleased]: https://github.com/dexpace/go-sdk/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/dexpace/go-sdk/releases/tag/v0.1.0
