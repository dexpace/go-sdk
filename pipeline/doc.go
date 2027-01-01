// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

// Package pipeline defines the request-processing contract at the heart of the
// SDK: a [Pipeline] runs an ordered chain of [Policy] values over an
// *http.Request and terminates in a [Transporter] that performs the network
// round-trip.
//
// A policy receives a [Request], may inspect or mutate its copy of the
// *http.Request, and then calls [Request.Next] to invoke the rest of the chain.
// Returning without calling Next short-circuits the pipeline — useful for cache
// hits or fast-fail validation. [Pipeline.Do] never mutates the caller's
// *http.Request and always closes its Body before returning, matching
// http.Client.Do.
//
// Each call to [Request.Next] hands the downstream chain an isolated copy of
// the request and its values, so policies and retry attempts cannot leak headers
// or values into the caller's request or sibling attempts. Calling Next more
// than once automatically closes the previous response body and rewinds the
// request body (unless [Request.RewindBody] was already called). Next also
// turns a (nil, nil) return from a policy or transport into an error naming its
// concrete type and replaces a nil response Body with [http.NoBody].
//
// The design intentionally leans on the standard library: requests and responses
// are net/http types, and *http.Client satisfies [Transporter] directly (or
// through the thin adapter in package transport). This package adds the
// composition seam, not a replacement for net/http.
//
// # Redirect handling
//
// net/http follows redirects below the pipeline. [New] and [NewStaged] guard an
// *http.Client passed to them, so that credentials stay on their origin and off
// plaintext connections. Package [github.com/dexpace/go-sdk/transport] documents
// the rules and what they do not cover, notably a custom [Transporter] that wraps
// its own *http.Client.
//
// # Stage ordering
//
// Most callers build a pipeline through the umbrella package's options, but the
// ordering is expressed here. A [Stage] names an anchor point in the standard
// policy order; [At], [Before], and [After] position a [Policy] relative to a
// stage; [NewStaged] resolves those placements into the flat ordered list that
// [New] runs. Resolution is stable: placements are ordered by stage, then by
// before/at/after, and ties keep insertion order. Placing two policies At the
// same stage runs them in insertion order (the second effectively "after" the
// first), which is how a built-in pillar is supplemented or replaced.
package pipeline
