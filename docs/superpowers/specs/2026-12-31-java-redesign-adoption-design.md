# Adopting the Java redesign in Go — analysis and design

**Date:** 2026-12-31
**Status:** Proposed; needs the maintainer's decisions in [§8](#8-decisions-needed)
**Source:** `dexpace/java-sdk` #601 ("replace the step pipeline with plugins and one engine") and its follow-ups #607–#614, read at `a3e09f01`
**Checked against:** this repository at `14dd048`, on Go 1.27.5 and 1.26.0

## 1. Conclusion

Most of the Java redesign should not be ported. Its largest parts, the sync/async
engine, the adapters, plugin ids and version checks, solve problems that
goroutines, `context` and Go modules already solve.

What carries over is a handful of principles, and asking whether Go honours them
turned up real bugs:

1. **Fix first.** Go has the same class of defects that drove the Java redesign,
   including credentials that leave their origin on a redirect. [§3](#3-defects-found)
   lists them. They need fixing whatever happens to the API.
2. **Then simplify the API.** Replace nine stages and 20 `With…` options with one
   struct, `pipeline.Chain`, whose field order is the execution order. Each feature
   package provides its own option, so the client no longer imports features it
   does not use.

A working prototype covers nearly all of it. It passes `go vet`, `golangci-lint` and
the full test suite with `-race`.

## 2. What Java changed, and what Go should do

| Java | Go | Why |
|---|---|---|
| One engine for sync and async; executors, schedulers, fork, context propagators, coroutine/Reactor/Netty adapters | **Not needed** | Goroutines and `context` |
| Plugins with ids, `requiredPlugins`, `minSdkVersion`, `before`/`after`, topological sort | **Reject** | A feature is a package that exports an option. `go.mod` resolves versions; a missing dependency does not compile |
| Two positions, once per call and once per attempt | **Adopt** | `pipeline.PerCall`, `pipeline.PerAttempt` |
| Runtime-owned slots nobody can misorder | **Adopt** | Named fields of `pipeline.Chain` |
| `newBuilder()` derives a pipeline that shares state | **Adopt** | `client.With(opts...)`, like `slog.Logger.With` |
| `chain.proceed` can be called again: closes the old response, re-sends the body, isolates attempts | **Adopt** | `Request.Next` does the same, with no signature change |
| `RequestOptions` per call | **Adapt** | The context deadline covers the whole call, request headers cover credentials and keys, and `retry.WithMaxRetries(ctx, n)` covers retries |
| Trusted origins, secret registry and a filter stage | **Adapt** | One guard in `http.Client.CheckRedirect` that denies by default; no registry |
| Redirect defaults: GET/HEAD only, 3 hops, no 303, no downgrade | **Only "no downgrade"** | The rest departs from `net/http` without need |
| Retry never waits less than the server asked, nor past the deadline, and never loses a response to an unreplayable body | **Adopt** | All three are bugs in Go today |
| Re-sends any POST whose body can be replayed | **Do not copy** | Risks duplicate writes. Java itself tracks this as open (#566) |
| `retryPredicate` / `delayStrategy` / extra pacing headers / attempt header | **`ShouldRetry` only** | A small policy already does the others |
| `timeout` and `attemptTimeout` | **Adapt** | Context deadline, plus `transport.WithHeaderTimeout` over `http.Transport.ResponseHeaderTimeout` |
| Bearer cache: one shared fetch, refresh ahead, each waiter keeps its deadline; evict and replay on 401 | **Adopt** | Go documents the 401 part but never implemented it |
| `Authenticator` and `SecurityRequirement` | **Adapt** | Auth options for different headers add up; for the same header the last wins |
| 11 typed events and a `Monitor` plugin | **`retry.Options.OnRetry` only** | Everything else is already observable from Go |
| Metrics SPI removed from core | **Adopt** | [Decision 3](#8-decisions-needed) |
| Call span plus attempt spans | **Fix attempt spans** | The application starts the call span, since only it knows the operation name |
| Logging levels, header and body logging | **Reject** | Fix what logging does today instead |
| Error body cap of 1 MiB; typed exception per status | **Take the cap** | `errors.As` and `StatusCode` cover the rest |
| `ResponseHandler`, `ParsedResponse`, `buffered`, `peek` | **One function** | `serde.DecodeResponse[T](client.Do(req))` |
| Published conformance kit | **Internal for now** | It found real bugs, but no policies exist outside this repository yet |
| Injectable `Clock` | **Not needed** | `testing/synctest` |
| Allocation gate in CI | **Adapt** | One `testing.AllocsPerRun` test |
| Credentials redact themselves | **Adopt** | `String`, `GoString` and `slog.LogValuer` |
| `OpenEnum`, `JsonField`, `QueryParams`, operation projection, leak detector, push SSE parser | **Reject** | Named string types, `json.RawMessage`, `url.Values`, the `bodyclose` linter and `iter.Seq2`. Revisit path templates with code generation |
| One module per adapter | **Not needed** | One module, laid out for the linker ([§5](#5-layout-and-the-linker)) |

## 3. Defects found

Each was shown by a test that asserts the correct behaviour and fails on
`14dd048`; the linked issues contain it. A second reviewer re-ran them and corrected the severities; the ones
below are the corrected ones.

### High

| # | What happens | Fix | Issue |
|---|---|---|---|
| H1 | **Credentials follow redirects.** `http.Client` redirects below the pipeline and only knows `Authorization` and `Cookie`. An `X-Api-Key` reaches any other host. Bearer, Basic and Digest reach a subdomain, another port, and plain `http`, despite `ErrInsecureTransport`. A key in the query leaks through `Referer`. | Guard `CheckRedirect` in package `transport`. Off the original origin, forward only headers that describe the message. Refuse `https` → `http`. | [#21](https://github.com/dexpace/go-sdk/issues/21) |
| H2 | **`Do` writes into the caller's request.** Sending one POST twice repeats its `Idempotency-Key`, so a server drops the second. A second client sends the first client's credential. A nil `Header` panics. | `Request.Next` hands on a private copy. | [#22](https://github.com/dexpace/go-sdk/issues/22) |
| H3 | **A shared token cache mixes identities.** `WithTokenCache` keys tokens by scope only, so two tenants with the same scopes share a token: tenant B's client sends tenant A's. The docs recommend sharing and give no warning. | Make the identity part of the key. | [#23](https://github.com/dexpace/go-sdk/issues/23) |
| H4 | **A bearer token is dropped five minutes before it expires.** If the token endpoint is down in that window, every request fails although the token is valid. Tokens that live five minutes or less are fetched for every request. A waiting call ignores its own deadline, and a credential that uses the client it authenticates deadlocks. | Keep using a valid token and refresh it in the background. One shared fetch; each waiter honours its own context. | [#24](https://github.com/dexpace/go-sdk/issues/24), [#25](https://github.com/dexpace/go-sdk/issues/25) |
| H5 | **The documented refresh on 401 does not exist.** A revoked token fails every request until it nears expiry. `CLAUDE.md`, `pipeline/stage.go` and the 2026-06-14 spec all claim otherwise. | Reject the token, fetch another, replay once. | [#26](https://github.com/dexpace/go-sdk/issues/26) |
| H6 | **Transport timeouts are never retried.** They match `context.DeadlineExceeded`, so retry takes them for the caller's deadline. `WithErrors` does not wrap them either. | Ask the caller's context instead of the error. | [#27](https://github.com/dexpace/go-sdk/issues/27) |
| H7 | **Query secrets leak through error text.** `*url.Error` contains the full URL. It reaches logs, spans and returned errors, next to the redacted `url` attribute. | Redact once, where the transport returns. | [#28](https://github.com/dexpace/go-sdk/issues/28) |

### Medium

| # | What happens | Fix | Issue |
|---|---|---|---|
| M1 | Attempts share headers. A retry sends the first attempt's `Date` and `traceparent`, reuses a digest nonce count, and repeats cookie-jar cookies. | Same change as H2 | [#29](https://github.com/dexpace/go-sdk/issues/29) |
| M2 | An unkeyed PATCH is sent up to four times after a 500, 502 or 504, as is a POST with idempotency off. After a transport error the same request is refused. This is documented and tested today. | [Decision 2](#8-decisions-needed) | [#57](https://github.com/dexpace/go-sdk/issues/57) |
| M3 | `Retry-After: 120` is retried after 60 s. A wait longer than the caller's deadline is slept through and the response is lost. Values above about 9.2 billion seconds overflow to no wait. | Return the response instead | [#30](https://github.com/dexpace/go-sdk/issues/30) |
| M4 | With a body that cannot be replayed, the caller gets "body is not replayable" instead of the server's 503, after waiting out the backoff. | Check before discarding the response | [#31](https://github.com/dexpace/go-sdk/issues/31) |
| M5 | Errors that cannot succeed are retried: a non-HTTPS URL, a bad certificate, a refused redirect (one loop sends 40 requests). | Treat as final | [#32](https://github.com/dexpace/go-sdk/issues/32) |
| M6 | If a policy fails before sending, the request body is never closed. A goroutine feeding an `io.Pipe` hangs for good. | Close it in `Do`, as `http.Client` does | [#33](https://github.com/dexpace/go-sdk/issues/33) |
| M7 | `DEXPACE_HTTP_TIMEOUT` also limits reading the body, so it cuts downloads and event streams. A malformed value such as `30` silently means no timeout. | Map it to the header timeout; report bad values | [#34](https://github.com/dexpace/go-sdk/issues/34), [#35](https://github.com/dexpace/go-sdk/issues/35) |
| M8 | Link pagination: a comma in a quoted parameter ends the walk with no error, so items go missing. Relative links fail. A next link on another origin receives the credential. | Quote-aware parser, resolve links, `ErrCrossOriginLink` | [#36](https://github.com/dexpace/go-sdk/issues/36), [#37](https://github.com/dexpace/go-sdk/issues/37), [#38](https://github.com/dexpace/go-sdk/issues/38) |
| M9 | Event streams reconnect forever, with no error, on a 204, an HTML page or an oversized event. `retry:` and `id:` fields without data are lost. | Follow the WHATWG rules | [#39](https://github.com/dexpace/go-sdk/issues/39), [#40](https://github.com/dexpace/go-sdk/issues/40) |
| M10 | Error bodies are cut at 8 KiB, so `DecodeInto` fails with a misleading JSON error. `Error()` prints the whole body, control characters included. | 1 MiB cap, say when a body was cut, print at most 1 KiB, quoted | [#41](https://github.com/dexpace/go-sdk/issues/41), [#45](https://github.com/dexpace/go-sdk/issues/45) |
| M11 | `WithCredential(nil)` sends anonymous requests. A nil policy panics on the first request, not at construction. | Panic in the constructor | [#42](https://github.com/dexpace/go-sdk/issues/42) |
| M12 | Digest does not escape user names, so `CORP\alice` can never log in. It also answers and caches a challenge that came from another origin. | Escape; ignore foreign challenges | [#43](https://github.com/dexpace/go-sdk/issues/43), [#44](https://github.com/dexpace/go-sdk/issues/44) |

### Low

- A policy that calls `Next` again without rewinding can send an empty body that the server accepts with a 200. ([#46](https://github.com/dexpace/go-sdk/issues/46))
- Bearer overwrites a caller's `Authorization`; the other three auth policies keep it. ([#47](https://github.com/dexpace/go-sdk/issues/47))
- Setting two auth options silently drops one. ([#48](https://github.com/dexpace/go-sdk/issues/48))
- Credentials print in clear through `fmt` and `slog`. ([#49](https://github.com/dexpace/go-sdk/issues/49))
- `return httperr.FromResponse(resp)` yields a non-nil error on success. ([#50](https://github.com/dexpace/go-sdk/issues/50))
- A cancel during backoff is reported as the previous transport error. ([#51](https://github.com/dexpace/go-sdk/issues/51))
- `EventStream` ignores the request's own context. ([#53](https://github.com/dexpace/go-sdk/issues/53))
- `WithLogging(nil)` reads `slog.Default()` once, at construction. A client built before the program sets up slog logs without attributes, or to the old logger. ([#54](https://github.com/dexpace/go-sdk/issues/54))
- A stalled error body delays a retry without a time limit. ([#52](https://github.com/dexpace/go-sdk/issues/52))
- A policy or transport that returns no response causes a panic in another package. ([#56](https://github.com/dexpace/go-sdk/issues/56))
- `WithRedirectPolicy` removes the redirect cap. ([#55](https://github.com/dexpace/go-sdk/issues/55))
- `If-None-Match: *` cannot be expressed with package `conditions`. ([#68](https://github.com/dexpace/go-sdk/issues/68))
- The docs say typed errors cover "non-2xx"; the code does 4xx and 5xx, which is right. ([#77](https://github.com/dexpace/go-sdk/issues/77))

## 4. Proposed API

### The chain

```go
package pipeline

// Chain describes a client. The fields are in execution order, each part wrapping
// the ones after it. Everything up to Retry runs once per call; everything after
// it runs again for every attempt.
type Chain struct {
	UserAgent   string
	PerCall     []Policy
	Idempotency Policy
	Retry       Policy
	Auth        []Policy
	PerAttempt  []Policy
	Observers   []Policy // see the request exactly as it is sent
	Transport   Transporter
}

type Option func(*Chain)

func PerCall(policies ...Policy) Option
func PerAttempt(policies ...Policy) Option
func Observe(policies ...Policy) Option
```

`dexpace.Option` is an alias of `pipeline.Option`. That solves the import cycle:
every feature already imports `pipeline`, and none needs the root package.

This one type replaces `Stage`, its nine constants, `Placement`, `At`, `Before`,
`After`, `NewStaged` and the unexported root config. The place a feature runs no
longer depends on where its option is listed; order matters only between options for
the same setting or the same slice. `pipeline.New(transport, policies...)` stays as
the escape hatch.

### Using it

```go
client := dexpace.New(
	auth.Bearer(cred, "things.read"),
	logging.Requests(logging.Options{}),
	dexpace.WithRetry(retry.Options{MaxRetries: 5}),
)

thing, err := serde.DecodeResponse[Thing](client.Do(req))

// Same connections and token, different settings.
batch := client.With(dexpace.WithRetry(retry.Options{MaxRetries: 10}))

// No retries for this call only.
req, _ = http.NewRequestWithContext(retry.WithMaxRetries(ctx, 0), http.MethodPost, url, body)
```

A third party needs one line to provide a feature, and it runs in the right place
wherever the caller lists it:

```go
func Sign(key []byte) pipeline.Option { return pipeline.PerAttempt(signer(key)) }
```

### Stronger contracts, same signatures

- **`Request.Next`** gives the rest of the chain its own copy of the request.
  Called again, it closes the previous response and rewinds the body.
- **`Pipeline.Do`** leaves the caller's request alone and always closes its body.
- **A header the caller set always wins**, in every built-in policy. A nil value
  means "send none", as in `httputil.ReverseProxy`.
- **`Request.Sends`** (new) reports how often the call was already sent. Logging and
  tracing record it as the resend count.

Two traps found while building this:

- Do not use `http.Request.Clone` for the copy. It also copies `Trailer`, which
  callers may fill in while the body is being sent.
- `MarkIdempotent` cannot stay as state shared by the whole call: with isolated
  attempts, one POST could go out with several keys. `net/http` already has a
  marker, an `Idempotency-Key` or `X-Idempotency-Key` entry with no value, so use that.

### What breaks

v0.1.0 is on the Go module proxy, so this would be v0.2.0.

| Today | Proposed |
|---|---|
| `WithCredential`, `WithBasicAuth`, `WithAPIKey`, `WithDigestAuth` | `auth.Bearer`, `auth.Basic`, `auth.APIKey`, `auth.Digest` |
| `WithTokenCache`, `NewBearerTokenPolicyWithCache` | Pass one `auth.Bearer` option to several clients. For a persistent cache: `auth.NewCachedBearerTokenPolicy(cache, identity, cred, scopes...)` |
| `WithLogging`, `WithTracing`, `WithErrors` | `logging.Requests`, `instrumentation.Tracing`, `httperr.Typed` |
| `WithConfig(cfg)` | `cfg.ClientOption()`, which returns an error for bad values; list it first |
| `WithPolicies` | `pipeline.PerAttempt` or `pipeline.Observe` |
| `WithPolicyBefore`, `WithPolicyAfter`, `NewStaged` | `pipeline.PerCall`, `pipeline.PerAttempt`, `pipeline.New` |
| `WithRedactionAllowlist` | Pass a `Redactor` to logging and tracing |
| `WithMetrics` and the `Meter` types | A `pipeline.Observe` policy, or a metrics `RoundTripper` |
| `Client.EventStream(ctx, req)` | `sse.Open(client, req)` |
| `httperr.FromResponse` returns `*ResponseError` | Returns `error` |
| `serde.JSON`, `Marshaler`, `Unmarshaler`, `Serde` | `encoding/json`; nothing accepted these interfaces |
| `Request.SetValue`, `Request.Value`, `MarkIdempotent`, `IsIdempotent` | Context values, and the header marker above |
| `Client.Pipeline` | Use the client itself; it is a `Transporter` |

The token-cache constructor gets a new name on purpose. Adding an `identity string`
before variadic `scopes ...string` would let old calls compile with a new meaning.

## 5. Layout and the linker

Go leaves unreferenced code out of the binary, so one module is enough. The root
package defeats that today: `New` names every constructor. Stripped size of a
program that makes one GET (linux/amd64, Go 1.27.5):

| Layout | Bytes | Over `net/http` |
|---|---|---|
| `net/http` only | 5,951,751 | |
| Today, `dexpace.New()` | 6,942,983 | +991 KB |
| Only logging moved out of `New` | 6,222,087 | +270 KB |
| Every option carries its own constructor (no API break) | 6,127,879 | +176 KB |
| **Proposed, `dexpace.New()`** | 6,045,959 | +94 KB |
| Proposed, with logging | 6,902,023 | +950 KB |

Almost all of the excess is one reference: logging brings in `log/slog` and
`encoding/json`. All auth schemes, tracing and metrics together are tens of KB.

**The bytes alone do not justify the break.** A program that already uses `slog` and
JSON gains little. The design reasons do: third-party features work like built-in
ones, and adding a feature no longer touches the root package.

Rules that follow from the measurements:

1. `New` names only the defaults: transport, retry, user agent, idempotency.
2. The root imports nothing that brings in standard packages `net/http` does not.
3. Features import `pipeline`, never the root, and choose their own place.
4. No package-level work: no `init`, registries, compiled regexps or `var X = New()`.
   The linker keeps these once the package is imported.
5. Do not split a package to save bytes. The linker already drops unused functions.
6. Optional helpers are functions, not `Client` methods.

A test in `internal/footprint` enforces rules 1–4 by checking the import graph and
the symbols of a minimal binary. It takes about two seconds with a warm build cache, and
compares names, not sizes, so toolchain updates should not break it.

## 6. Costs

- **Per call:** isolation adds about 10 allocations, 3 KB and 2 µs to a default GET.
  A loopback round trip takes about 45 µs. This is the price of H2 and M1.
- **Discovery:** options live in several packages instead of one list. The doc
  comment on `New` links to them.
- **Behaviour changes to announce:**
  - Redirects to a subdomain or another port lose custom headers and credentials. `transport.WithRedirectPolicy` can put one back.
  - A 500, 502 or 504 no longer re-sends an unkeyed POST or PATCH.
  - A timed-out attempt is now retried, so a call without a context deadline can take several times the timeout.
  - A `Retry-After` longer than `MaxDelay` returns the response at once.
  - Re-sending the same failed request object gets a new idempotency key, unless the caller sets one.
  - Failed attempts and 5xx responses are logged at WARN (today ERROR and INFO).

## 7. Build order

Each step is one pull request that leaves `main` green. Its failing probes become
its regression tests.

1. **Isolation** (`pipeline`): H2, M1, M6, H7, the `Next` contract, `TransporterFunc`. Everything else relies on this.
2. **Redirects** (`transport`): H1 and the header timeout.
3. **Retry**: H6, M2–M5, `ShouldRetry`, `OnRetry`, `WithMaxRetries`.
4. **Auth**: H3–H5, M12, caller-set headers win, redaction. Needs step 1, or a retry would re-send a stale token.
5. **Layout**: `Chain`, feature options, `Client.With`, the footprint test, M7, M11.
6. **Values and streams**: `httperr`, `serde`, `pagination`, `sse`: M8–M10.
7. **Observability**: logging and tracing attributes.
8. **Guard rails**: internal conformance kit, allocation test, Go 1.27 in CI; README, `CLAUDE.md` and CHANGELOG.

H1 and H3 are the ones to ship soonest, and neither has to wait for the new API.
H1 changes no signature. For H3, the new constructor can be added and the old one
deprecated.

### Issues for the proposals

| Proposal | Issue |
|---|---|
| New layout | [#59](https://github.com/dexpace/go-sdk/issues/59), [#60](https://github.com/dexpace/go-sdk/issues/60) |
| `Client.With` | [#61](https://github.com/dexpace/go-sdk/issues/61) |
| `retry.WithMaxRetries`, `OnRetry`, `ShouldRetry`, net/http's idempotency marker | [#62](https://github.com/dexpace/go-sdk/issues/62), [#63](https://github.com/dexpace/go-sdk/issues/63), [#64](https://github.com/dexpace/go-sdk/issues/64), [#65](https://github.com/dexpace/go-sdk/issues/65) |
| Metrics interfaces, span attributes, cost of disabled logging | [#58](https://github.com/dexpace/go-sdk/issues/58), [#66](https://github.com/dexpace/go-sdk/issues/66), [#67](https://github.com/dexpace/go-sdk/issues/67) |
| `serde.DecodeResponse`, unused codec interfaces | [#71](https://github.com/dexpace/go-sdk/issues/71), [#72](https://github.com/dexpace/go-sdk/issues/72) |
| `formdata.FileAt` | [#70](https://github.com/dexpace/go-sdk/issues/70) |
| URL fragments in logs | [#69](https://github.com/dexpace/go-sdk/issues/69) |
| Conformance kit, timing tests, allocation limits, Go 1.27 in CI | [#73](https://github.com/dexpace/go-sdk/issues/73), [#74](https://github.com/dexpace/go-sdk/issues/74), [#75](https://github.com/dexpace/go-sdk/issues/75), [#76](https://github.com/dexpace/go-sdk/issues/76) |

## 8. Decisions needed

1. **Break the API for the new layout?** Recommended: yes, as v0.2.0. It is cheapest
   now, and most of the gain is in the design. *If not:* have each option carry its
   own constructor. That keeps the API and most of the bytes, but third parties
   still cannot provide options.
2. **Stop re-sending unkeyed writes after 500, 502 and 504?** Recommended: yes. A
   failed call is visible; a duplicate write is not. It makes Go stricter than Java
   and than azcore, and reverses a documented, tested choice. `ShouldRetry`, or an
   idempotency key, opts back in.
3. **Delete the metrics SPI?** Recommended: yes, with less conviction. It works, but
   lacks attributes OpenTelemetry expects, and a metrics policy is about ten lines.
   Keeping it costs no bytes in the new layout.

## 9. Deferred

- `AttemptTimeout` covering connect and upload, if `WithHeaderTimeout` proves too narrow.
- A client-wide list of trusted origins.
- API keys in query parameters.
- Hedged requests.
- Stopping on a repeated page token.
- A public conformance kit, once policies exist outside this repository.

## 10. How this was checked, and what was not

Eight agents each took one area, and had to prove a problem on the Go code before
proposing anything. Two more reviewed adversarially: one re-ran the evidence, one
challenged the API and built the combined prototype. The main probes of every area
were then run again on clean clones, along with the prototype and the binary sizes.
The redirect and auth probes, and the prototype's tests, also ran on Go 1.26.0.

Not verified:

- Real Digest servers, and proxies beyond a refused connection. HTTP/2 was covered only for body rewind and header timeouts.
- How often real servers send relative or titled `Link` headers, or stream retry-only blocks.
- OpenTelemetry's exact requirement levels for the attributes mentioned in decision 3.
- The conformance kit and the allocation test, which are designed but not in the prototype.
- Known leak left open: an unparsable `Location` header still appears in `net/http`'s error text.
