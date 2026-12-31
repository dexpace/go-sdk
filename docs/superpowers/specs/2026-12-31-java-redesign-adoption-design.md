# Adopting the Java redesign in Go — analysis and design

**Date:** 2026-12-31
**Status:** Approved by the maintainer on 2026-12-31 with the decisions in [§8](#8-decisions); revised after an independent review ([§10](#10-review-record))
**Tracking:** [#78](https://github.com/dexpace/go-sdk/issues/78)
**Source:** `dexpace/java-sdk` #601 ("replace the step pipeline with plugins and one engine") and its follow-ups #607–#614, read at `a3e09f01`
**Checked against:** this repository at `14dd048`, on Go 1.27.5 and 1.26.0

## 1. Conclusion

Most of the Java redesign should not be ported. Its largest parts, the sync/async
engine, the adapters, plugin ids and version checks, solve problems that
goroutines, `context` and Go modules already solve.

What carries over is a handful of principles, and asking whether Go honours them
turned up real bugs:

1. **Fix first, without breaking the API.** Go has the same class of defects that
   drove the Java redesign, including credentials that leave their origin on a
   redirect. [§3](#3-defects-found) lists them. All of the high and medium ones can be
   fixed with today's signatures.
2. **Then move to the new layout, in its own release.** One exported struct,
   `pipeline.Chain`, replaces nine stages, and each feature package provides its own
   option. That is a simpler API, but no fix depends on it.

An earlier version of this document tied the two together and gave a wrong reason for
the break: it said packages outside this module cannot provide options. They can.

## 2. What Java changed, and what Go should do

| Java | Go | Why |
|---|---|---|
| One engine for sync and async; executors, schedulers, fork, context propagators, coroutine/Reactor/Netty adapters | **Not needed** | Goroutines and `context` |
| Plugins with ids, `requiredPlugins`, `minSdkVersion`, `before`/`after`, topological sort | **Reject** | A feature is a package that exports an option. `go.mod` resolves versions; a missing dependency does not compile |
| Two positions, once per call and once per attempt, both outside auth | **Adopt with the layout** | `pipeline.PerCall`, `pipeline.PerAttempt`, and a place after auth for signers |
| Runtime-owned slots nobody can misorder | **Adopt with the layout** | Named fields of `pipeline.Chain` |
| `newBuilder()` derives a pipeline that shares state | **Adopt** | `client.With(opts...)`, like `slog.Logger.With` |
| `chain.proceed` can be called again: closes the old response, re-sends the body, isolates attempts | **Adopt** | `Request.Next` does the same, with no signature change |
| `RequestOptions` per call | **Adapt** | The context deadline covers the whole call, request headers cover credentials and keys, and `retry.WithMaxRetries(ctx, n)` covers retries |
| Trusted origins, secret registry and a filter stage | **Adapt** | One guard in `http.Client.CheckRedirect` that denies by default; no registry |
| Redirect defaults: GET/HEAD only, 3 hops, no 303, no downgrade | **Only "no downgrade"** | The rest departs from `net/http`. One consequence stays: a 307 or 308 to another https origin still delivers the request body there |
| Retry never waits less than the server asked, nor past the deadline, and never loses a response to an unreplayable body | **Adopt** | All three are bugs in Go today |
| Re-sends any POST whose body can be replayed | **Do not copy** | Risks duplicate writes. Java itself tracks this as open (#566) |
| `retryPredicate` / `delayStrategy` / extra pacing headers / attempt header | **`ShouldRetry` only** | A small policy already does the others |
| `timeout`, `attemptTimeout`, and the transports' limit on the pause between body reads | **Adapt** | The context deadline covers the call. One small policy covers the other two ([§4](#timeouts)) |
| Bearer cache: one shared fetch, refresh ahead, each waiter keeps its deadline; evict and replay on 401 | **Adopt** | Go documents the 401 part but never implemented it. It needs the rules in [§4](#bearer-tokens) |
| `Authenticator` and `SecurityRequirement` | **Adapt** | Auth options for different headers add up; for the same header the last wins |
| 11 typed events and a `Monitor` plugin | **`retry.Options.OnRetry` only** | Token fetches and connections can be observed from Go already. Redirect hops cannot; logs and spans should show the final URL when it differs |
| Metrics SPI removed from core | **Adopt** | [Decision 3](#8-decisions) |
| Call span plus attempt spans | **Fix attempt spans** | The application starts the call span, since only it knows the operation name |
| Logging levels, header and body logging | **Reject** | Fix what logging does today instead |
| Error body cap of 1 MiB; typed exception per status | **Take the cap** | `errors.As` and `StatusCode` cover the rest |
| `ResponseHandler`, `ParsedResponse`, `buffered`, `peek` | **One function** | `serde.DecodeResponse[T](client.Do(req))` |
| Conformance kit (internal in Java too) | **Internal for now** | It found real bugs, but no policies exist outside this repository yet |
| Injectable `Clock` | **Not needed** | `testing/synctest` |
| Allocation gate in CI | **Adapt** | One `testing.AllocsPerRun` test |
| Redirects run outside retry and auth, so each hop is judged by itself | **Adapt** | In Go they happen inside `http.Client`, below both. Every policy that sends again must check which request a response answers |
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
| H1 | **Credentials follow redirects.** `http.Client` redirects below the pipeline and only knows `Authorization` and `Cookie`. An `X-Api-Key` reaches any other host. Bearer, Basic and Digest reach a subdomain, another port, and plain `http`, despite `ErrInsecureTransport`. A key in the query leaks through `Referer`. | Guard `CheckRedirect` in package `transport`. Off the original origin, forward only headers that describe the message. Refuse `https` → `http`. Apply it in `pipeline.New` too. | [#21](https://github.com/dexpace/go-sdk/issues/21) |
| H2 | **`Do` writes into the caller's request.** Sending one POST twice repeats its `Idempotency-Key`, so a server drops the second. A second client sends the first client's credential. A nil `Header` panics. | `Request.Next` hands on a private copy. | [#22](https://github.com/dexpace/go-sdk/issues/22) |
| H3 | **A shared token cache mixes identities.** `WithTokenCache` keys tokens by scope only, so two tenants with the same scopes share a token: tenant B's client sends tenant A's. The docs recommend sharing and give no warning. | Key by the credential value as well, with an id that differs between processes. | [#23](https://github.com/dexpace/go-sdk/issues/23) |
| H4 | **A bearer token is dropped five minutes before it expires.** If the token endpoint is down in that window, every request fails although the token is valid. Tokens that live five minutes or less are fetched for every request. A waiting call ignores its own deadline, and a credential that uses the client it authenticates deadlocks. | Keep using a valid token and refresh it in the background. One shared fetch; each waiter honours its own context. | [#24](https://github.com/dexpace/go-sdk/issues/24), [#25](https://github.com/dexpace/go-sdk/issues/25) |
| H5 | **The documented refresh on 401 does not exist.** A revoked token fails every request until it nears expiry. `CLAUDE.md`, `pipeline/stage.go` and the 2026-06-14 spec all claim otherwise. | Reject the token, fetch another, replay once, under the rules in [§4](#bearer-tokens). | [#26](https://github.com/dexpace/go-sdk/issues/26) |
| H6 | **Transport timeouts are never retried.** They match `context.DeadlineExceeded`, so retry takes them for the caller's deadline. `WithErrors` does not wrap them either. | Ask the caller's context instead of the error. | [#27](https://github.com/dexpace/go-sdk/issues/27) |
| H7 | **Query secrets leak through error text.** `*url.Error` contains the full URL. It reaches logs, spans and returned errors, next to the redacted `url` attribute. | Redact once, where the transport returns. | [#28](https://github.com/dexpace/go-sdk/issues/28) |
| H8 | **A webhook verifier with an empty secret accepts forged signatures.** `NewVerifier` does not check the secret, so an unset variable turns verification off. | Panic in the constructor. | [#80](https://github.com/dexpace/go-sdk/issues/80) |

### Medium

| # | What happens | Fix | Issue |
|---|---|---|---|
| M1 | Attempts share headers. A retry sends the first attempt's `Date` and `traceparent`, reuses a digest nonce count, and repeats cookie-jar cookies. | Same change as H2 | [#29](https://github.com/dexpace/go-sdk/issues/29) |
| M2 | An unkeyed PATCH is sent up to four times after a 500, 502 or 504, as is a POST with idempotency off. After a transport error the same request is refused. This is documented and tested today. | [Decision 2](#8-decisions) | [#57](https://github.com/dexpace/go-sdk/issues/57) |
| M3 | `Retry-After: 120` is retried after 60 s. A wait longer than the caller's deadline is slept through and the response is lost. Values above about 9.2 billion seconds overflow to no wait. | Return the response instead; a separate `MaxWait` for this limit | [#30](https://github.com/dexpace/go-sdk/issues/30) |
| M4 | With a body that cannot be replayed, the caller gets "body is not replayable" instead of the server's 503, after waiting out the backoff. | Check before discarding the response | [#31](https://github.com/dexpace/go-sdk/issues/31) |
| M5 | Errors that cannot succeed are retried: a non-HTTPS URL, a bad certificate, a refused redirect (one loop sends 40 requests). | Treat as final | [#32](https://github.com/dexpace/go-sdk/issues/32) |
| M6 | If a policy fails before sending, the request body is never closed. A goroutine feeding an `io.Pipe` hangs for good. | Close it in `Do`, as `http.Client` does | [#33](https://github.com/dexpace/go-sdk/issues/33) |
| M7 | `DEXPACE_HTTP_TIMEOUT` also limits reading the body, so it cuts downloads and event streams. A malformed value such as `30` silently means no timeout. | Limit the time to headers and the pause between body reads; report bad values | [#34](https://github.com/dexpace/go-sdk/issues/34), [#35](https://github.com/dexpace/go-sdk/issues/35) |
| M8 | Link pagination: a comma in a quoted parameter ends the walk with no error, so items go missing. Relative links fail. A next link on another origin receives the credential. | Quote-aware parser, resolve links, `ErrCrossOriginLink` | [#36](https://github.com/dexpace/go-sdk/issues/36), [#37](https://github.com/dexpace/go-sdk/issues/37), [#38](https://github.com/dexpace/go-sdk/issues/38) |
| M9 | Event streams reconnect forever, with no error, on a 204, an HTML page or an oversized event. `retry:` and `id:` fields without data are lost. | Follow the WHATWG rules | [#39](https://github.com/dexpace/go-sdk/issues/39), [#40](https://github.com/dexpace/go-sdk/issues/40) |
| M10 | Error bodies are cut at 8 KiB, so `DecodeInto` fails with a misleading JSON error. `Error()` prints the whole body, control characters included. | 1 MiB cap, say when a body was cut, print at most 1 KiB, quoted | [#41](https://github.com/dexpace/go-sdk/issues/41), [#45](https://github.com/dexpace/go-sdk/issues/45) |
| M11 | `WithCredential(nil)` sends anonymous requests. A nil policy panics on the first request, not at construction. | Panic in the constructor | [#42](https://github.com/dexpace/go-sdk/issues/42) |
| M12 | Digest does not escape user names, so `CORP\alice` can never log in. It also answers and caches a challenge that came from another origin. | Escape; ignore foreign challenges | [#43](https://github.com/dexpace/go-sdk/issues/43), [#44](https://github.com/dexpace/go-sdk/issues/44) |
| M13 | A write is sent again because of the answer to its redirect target: POST, 303, then a GET that fails with a 503 sends the POST up to four times. Digest does the same on a 401. | A response counts only if it answers the method that was sent | [#79](https://github.com/dexpace/go-sdk/issues/79) |

### Low

- A policy that calls `Next` again without rewinding can send an empty body that the server accepts with a 200. ([#46](https://github.com/dexpace/go-sdk/issues/46))
- Bearer overwrites a caller's `Authorization`; the other three auth policies keep it. ([#47](https://github.com/dexpace/go-sdk/issues/47))
- Setting two auth options silently drops one. ([#48](https://github.com/dexpace/go-sdk/issues/48))
- An empty bearer token is sent as `Authorization: Bearer ` with nothing after it. ([#81](https://github.com/dexpace/go-sdk/issues/81))
- Credentials, and the webhook secret, print in clear through `fmt` and `slog`. ([#49](https://github.com/dexpace/go-sdk/issues/49))
- `return httperr.FromResponse(resp)` yields a non-nil error on success. ([#50](https://github.com/dexpace/go-sdk/issues/50))
- A cancel during backoff is reported as the previous transport error. ([#51](https://github.com/dexpace/go-sdk/issues/51))
- `EventStream` ignores the request's own context. ([#53](https://github.com/dexpace/go-sdk/issues/53))
- `WithLogging(nil)` reads `slog.Default()` once, at construction. A client built before the program sets up slog logs without attributes, or to the old logger. ([#54](https://github.com/dexpace/go-sdk/issues/54))
- A stalled error body delays a retry without a time limit. ([#52](https://github.com/dexpace/go-sdk/issues/52))
- A policy or transport that returns no response causes a panic in another package. ([#56](https://github.com/dexpace/go-sdk/issues/56))
- `WithRedirectPolicy` removes the redirect cap. ([#55](https://github.com/dexpace/go-sdk/issues/55))
- `If-None-Match: *` cannot be expressed with package `conditions`. ([#68](https://github.com/dexpace/go-sdk/issues/68))
- The docs say typed errors cover "non-2xx"; the code does 4xx and 5xx, which is right. ([#77](https://github.com/dexpace/go-sdk/issues/77))

## 4. Design

### The fixes, on today's signatures

These contracts change; no signature does.

- **`Request.Next`** gives the rest of the chain its own copy of the request. Called
  again, it closes the previous response, rewinds the body, or returns the rewind
  error and sends nothing.
- **`Pipeline.Do`** leaves the caller's request alone and always closes its body.
- **A response answers this request only if** `resp.Request.Method` is the method that
  was sent. For a 401, the redirect chain must also have stayed on the origin. Retry,
  bearer and Digest share the rule.
- **Every option carries its own constructor**, so `New` names only the defaults and
  the linker drops the rest ([§5](#5-layout-and-the-linker)).

New and additive: `Client.With`, `retry.WithMaxRetries(ctx, n)`, `OnRetry`,
`ShouldRetry` and `MaxWait` on `retry.Options`, `Request.Sends` (how often the call was
already sent), `pipeline.TransporterFunc`, `serde.DecodeResponse`, `conditions.Any` and
`formdata.FileAt`.

Two traps:

- Do not use `http.Request.Clone` for the copy. It also copies `Trailer`, which callers
  may fill in while the body is being sent.
- `MarkIdempotent` is state shared by the whole call. `Next` has to copy the request's
  values as well, or one POST can go out with several keys.

### Headers the caller set

| Value in `req.Header` | Meaning |
|---|---|
| Text | The caller's value stays |
| `nil` or an empty list | Send none |
| One blank string | Not set; the policy fills it in. Wrappers produce this when they pass on an empty option |

Exceptions: a blank `User-Agent` means "send none", as `net/http` documents. An
`Idempotency-Key` entry with no value sends no key and also marks the request as safe to
repeat, which is `net/http`'s own convention.

### Bearer tokens

- One shared fetch, on its own goroutine. Each caller waits under its own context. The
  fetch is given up only when nobody waits for it any more, so interactive logins keep
  working.
- A valid token is used while it is refreshed. In its last ten seconds or so, wait for the
  new one and fall back to the old one if the refresh fails.
- A failed fetch stays retryable, as today. A credential can say that an error is final.
- After a 401 that answers this request, reject the token, fetch another and replay once.
  Keep using a rejected token that has not expired if there is no better one. If the new
  token is refused too, wait before rejecting another.
- Tell the credential which token was refused, in a new field of `TokenRequestOptions`.
  Many credentials keep a cache of their own and would return the same token.

### Timeouts

One policy with two limits: the time until an attempt's response headers arrive, and the
longest pause between two reads of the body. `DEXPACE_HTTP_TIMEOUT` sets both. A limit on
the headers alone would let a response that stalls half way block for good, which today's
timeout prevents.

### The new layout

```go
package pipeline

// Chain describes a client. The fields are in execution order, each part wrapping
// the ones after it. Everything up to Retry runs once per call; everything after
// it runs again for every attempt.
type Chain struct {
	UserAgent   string
	Idempotency Policy
	PerCall     []Policy
	Retry       Policy
	PerAttempt  []Policy
	Auth        []Policy
	Sign        []Policy // sees the authenticated request
	Observers   []Policy // log, trace, measure
	Transport   Transporter
}

type Option func(*Chain)

// Auth installs p as the policy that owns the given header, replacing the one before.
func Auth(header string, p Policy) Option
```

`dexpace.Option` becomes an alias of `pipeline.Option`. Every feature already imports
`pipeline`, and none needs the root package.

```go
client := dexpace.New(
	auth.Bearer(cred, "things.read"),
	logging.Requests(logging.Options{}),
)
thing, err := serde.DecodeResponse[Thing](client.Do(req))

other := client.With(auth.Bearer(tenantB)) // same connections, another identity
```

What the review changed in this shape:

- `PerAttempt` runs before auth. After it, a policy that fails over to another host would
  change the URL when the HTTPS check has passed and the token is attached.
- `Idempotency` runs before `PerCall`, so that an audit policy can record the key.
- `Auth` is exported. Without it, a derived client could not replace a third party's auth
  policy and would keep sending the first identity.
- Settings from the environment must lose to explicit options wherever they are listed,
  and must leave alone what no variable sets.
- An option that edits retry settings is needed next to one that replaces them.
  Otherwise changing one setting drops a service's `ShouldRetry`.

### What the layout breaks

| Today | Proposed |
|---|---|
| `WithCredential`, `WithBasicAuth`, `WithAPIKey`, `WithDigestAuth` | `auth.Bearer`, `auth.Basic`, `auth.APIKey`, `auth.Digest` |
| `WithTokenCache` | Pass one `auth.Bearer` option to several clients. For a cache that outlives the process, a constructor in which the caller names the identity; it refuses an empty name |
| `WithLogging`, `WithTracing`, `WithErrors` | `logging.Requests`, `instrumentation.Tracing`, `httperr.Typed` |
| `WithConfig(cfg)` | An option from package `config` that also returns an error for bad values |
| `WithPolicies` | `pipeline.Observe` keeps the place; `pipeline.PerAttempt` for policies that change the request |
| `WithPolicyBefore`, `WithPolicyAfter`, `NewStaged` | `pipeline.PerCall`, `pipeline.PerAttempt`, `pipeline.New` |
| `WithRedactionAllowlist` | Pass a `Redactor` to logging and tracing |
| `WithMetrics` and the `Meter` types | A `pipeline.Observe` policy, or a metrics `RoundTripper` ([decision 3](#8-decisions)) |
| `Client.EventStream(ctx, req)` | `sse.Open(client, req.WithContext(ctx))`; without `WithContext` the stream can no longer be cancelled |
| `httperr.FromResponse` returns `*ResponseError` | Returns `error` |
| `serde.JSON`, `Marshaler`, `Unmarshaler`, `Serde` | `encoding/json`; nothing accepted these interfaces |
| `Request.SetValue`, `Request.Value`, `MarkIdempotent`, `IsIdempotent` | Context values, and `net/http`'s header marker |
| `Client.Pipeline` | Use the client itself; it is a `Transporter` |

## 5. Layout and the linker

Go leaves unreferenced code out of the binary, so one module is enough. Two things
decide how much of that a program gets: whether `New` names a feature's constructor, and
whether the root imports the feature at all. Stripped sizes (linux/amd64, Go 1.27.5):

| Program | `net/http` only | Today | Options carry their constructor | New layout |
|---|---|---|---|---|
| One GET, nothing else | 5,951,751 | 6,942,983 | 6,127,879 | 6,045,959 |
| Service: slog, JSON, bearer, logging, retry, typed errors | 7,225,504 | 7,381,152 | 7,389,344 | 7,381,152 |
| Command-line tool: JSON, bearer, typed errors | 6,688,928 | 6,930,592 | 6,856,864 | 6,844,576 |

The rows come from separate builds with slightly different flags; compare within a row.
In the two realistic programs the third column also contains all the fixes.

- **Carrying the constructor is enough to drop unused SDK code.** It breaks nothing.
- **The new layout adds little to that:** 0 to 12 KB in realistic programs. Only a program
  that uses neither slog nor JSON gains more, since importing those packages runs their
  initialisation even when nothing is used.
- About three quarters of today's excess comes from one reference, to logging.

Rules that follow, for either layout:

1. `New` names only the defaults: transport, retry, user agent, idempotency.
2. No package-level work: no `init`, registries, compiled regexps or `var X = New()`. The
   linker keeps these once the package is imported.
3. Do not split a package to save bytes. The linker already drops unused functions.
4. With the new layout also: the root imports nothing that brings in standard packages
   `net/http` does not, and features import `pipeline`, never the root.

A test that builds a minimal program and checks which SDK packages appear in it guards
these rules. It has to compare its list with `go list ./...`, or a new package goes
unnoticed.

## 6. Costs

- **Per call:** isolation adds about 10 allocations, 3 KB and 2 µs to a default GET.
  A loopback round trip takes about 45 µs. This is the price of H2 and M1.
- **Behaviour changes to announce with the fixes:**
  - Redirects to a subdomain or another port lose custom headers and credentials, and a redirect from https to http fails. `transport.WithRedirectPolicy` can put a header back.
  - A 500, 502 or 504 no longer re-sends an unkeyed POST or PATCH ([decision 2](#8-decisions)). No write is re-sent for the answer to its redirect target.
  - A timed-out attempt is now retried, so a call without a context deadline can take several times the timeout.
  - A `Retry-After` longer than `MaxWait` returns the response at once.
  - Re-sending the same failed request object gets a new idempotency key, unless the caller sets one.
  - A caller's `Authorization` header wins over a bearer credential.
  - Two auth options for different headers are both sent. For the same header the last wins.
  - A cache on disk is read only by the process that wrote it, until callers name an identity.
  - `GetToken` runs on another goroutine and does not see the caller's cancellation.
  - Failed attempts and 5xx responses are logged at WARN (today ERROR and INFO).
  - Nil credentials and policies, and an empty webhook secret, panic at construction.
- **The new layout** spreads options over several packages, and is a break for every user.

## 7. Releases and build order

Each issue's reproduction becomes its regression test. Docs, examples and the CHANGELOG
entry belong to each pull request.

1. **Security fixes (v0.1.1):** [#21](https://github.com/dexpace/go-sdk/issues/21), [#23](https://github.com/dexpace/go-sdk/issues/23) and [#80](https://github.com/dexpace/go-sdk/issues/80). None changes a signature.
   The redirect fix has to include the part of [#32](https://github.com/dexpace/go-sdk/issues/32) that treats a refused redirect as
   final, or it is retried.
2. **The other fixes (v0.2.0),** still without a break but with changed behaviour:
   1. Isolation (`pipeline`): H2, M1, M6, H7, the `Next` contract. The rest relies on it.
   2. Retry: H6, M2–M5, M13.
   3. Auth: H4, H5, M12, headers the caller set. Needs isolation, or a retry would take its own old token for the caller's.
   4. Timeouts and configuration: M7, M11.
   5. Values and streams: M8–M10.
   6. Options that carry their constructor, `Client.With`, and the other additions.
   7. Logging and tracing.
   8. Conformance kit, timing tests, allocation limits, Go 1.27 in CI.
3. **The breaks (v0.3.0):** the new layout ([#82](https://github.com/dexpace/go-sdk/issues/82), [#60](https://github.com/dexpace/go-sdk/issues/60)) together with
   [#50](https://github.com/dexpace/go-sdk/issues/50), [#53](https://github.com/dexpace/go-sdk/issues/53), [#58](https://github.com/dexpace/go-sdk/issues/58) and [#72](https://github.com/dexpace/go-sdk/issues/72), so that users move once.

### Issues for the proposals

| Proposal | Issue |
|---|---|
| Options that carry their constructor | [#59](https://github.com/dexpace/go-sdk/issues/59) |
| New layout, positions for custom policies | [#82](https://github.com/dexpace/go-sdk/issues/82), [#60](https://github.com/dexpace/go-sdk/issues/60) |
| `Client.With` | [#61](https://github.com/dexpace/go-sdk/issues/61) |
| `WithMaxRetries`, `OnRetry`, `ShouldRetry`, `net/http`'s idempotency marker | [#62](https://github.com/dexpace/go-sdk/issues/62), [#63](https://github.com/dexpace/go-sdk/issues/63), [#64](https://github.com/dexpace/go-sdk/issues/64), [#65](https://github.com/dexpace/go-sdk/issues/65) |
| Metrics interfaces, span attributes, cost of disabled logging | [#58](https://github.com/dexpace/go-sdk/issues/58), [#66](https://github.com/dexpace/go-sdk/issues/66), [#67](https://github.com/dexpace/go-sdk/issues/67) |
| `serde.DecodeResponse`, unused codec interfaces | [#71](https://github.com/dexpace/go-sdk/issues/71), [#72](https://github.com/dexpace/go-sdk/issues/72) |
| `formdata.FileAt` | [#70](https://github.com/dexpace/go-sdk/issues/70) |
| URL fragments in logs | [#69](https://github.com/dexpace/go-sdk/issues/69) |
| Conformance kit, timing tests, allocation limits, Go 1.27 in CI | [#73](https://github.com/dexpace/go-sdk/issues/73), [#74](https://github.com/dexpace/go-sdk/issues/74), [#75](https://github.com/dexpace/go-sdk/issues/75), [#76](https://github.com/dexpace/go-sdk/issues/76) |

## 8. Decisions

Taken by the maintainer on 2026-12-31.

1. **The new layout is built after the fixes, as its own release** ([#82](https://github.com/dexpace/go-sdk/issues/82), [#60](https://github.com/dexpace/go-sdk/issues/60)). It is a
   judgement about API quality, not a need.
   *For:* nine stages and most of the 20 root options become one struct and a few
   functions; each option is documented next to its feature; a client's parts can be read
   and replaced; about 300 fewer lines. No users are known, so it is cheap now.
   *Against:* no defect needs it; it saves almost no bytes over options that carry their
   constructor; and the review found several mistakes in the first version of the shape,
   so it should not be hurried.
2. **Unkeyed writes are no longer re-sent after 500, 502 and 504** ([#57](https://github.com/dexpace/go-sdk/issues/57)). A failed
   call is visible; a duplicate write is not. It makes Go stricter than Java and than
   azcore, and reverses a documented, tested choice. `ShouldRetry`, or an idempotency key,
   opts back in.
3. **The metrics interfaces are deleted** in the same release as the new layout
   ([#58](https://github.com/dexpace/go-sdk/issues/58)). They work, but lack attributes OpenTelemetry expects, and a metrics policy
   is short.

## 9. Deferred

- A client-wide list of trusted origins.
- API keys in query parameters.
- Hedged requests.
- Stopping on a repeated page token.
- A public conformance kit, once policies exist outside this repository.

## 10. Review record

**Analysis.** Eight agents each took one area and had to prove a problem on the Go code
before proposing anything. Two more challenged the evidence and the API, and built a
prototype.

**Independent review.** Seven new reviewers received the proposal, the prototype and the
issues, but none of the earlier conclusions. They covered runtime correctness, security, Go API design, whether the plan was needed at
all, migration, fidelity to Java, and the truth of every claim. Two verifiers then tried to
refute their 80 findings; one was refuted. All 36 reproductions in the issues ran as
written. The review changed this document in these ways:

- The main reason given for the API break was false, and the fixes turned out not to need it.
- The fix proposed for H3 did not close the leak, and H1 stayed open through `pipeline.New`.
- The 401 replay could repeat writes, disable a client, or do nothing for credentials that cache.
- The order of the chain, the header rules and the timeout design were wrong in the cases described in §4.
- Three more defects in the current code: H8, M13 and the empty bearer token.

**The prototype is not a base to build from.** It proves that the design holds together,
and all 36 reproductions pass on it once ported, but it has bugs the current code does not:

- an event stream ends silently when a reconnect is dropped;
- one failed token fetch fails every waiting call, and a fetch is cut off after a minute;
- a 401 from a redirect target repeats the write;
- the helper that drains responses races with body wrappers;
- an idempotency header named `X-Idempotency-Key` is erased;
- `ShouldRetry` is also asked about successful responses;
- the environment option overrides explicit settings.

**Not verified:**

- Real Digest servers and identity providers, and proxies beyond a refused connection.
- How often real servers send relative or titled `Link` headers, or stream retry-only blocks.
- OpenTelemetry's requirement levels for the attributes in decision 3.
- The corrected auth rules and chain order were tried in one copy, and the no-break version of the fixes in another, but never together. The `Sign` field and `MaxWait` have not been built.

**Known limits that stay:**

- A `Transporter` that wraps its own `http.Client`, and a credential added by a `RoundTripper`, are outside the redirect guard.
- A 307 or 308 to another https origin still delivers the request body there.
- An unparsable `Location` header still appears in `net/http`'s error text.
