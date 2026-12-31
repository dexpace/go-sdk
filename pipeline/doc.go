// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

// Package pipeline defines the request-processing contract at the heart of the
// SDK: a [Pipeline] runs an ordered chain of [Policy] values over an
// *http.Request and terminates in a [Transporter] that performs the network
// round-trip.
//
// A policy receives a [Request], may inspect or mutate the underlying
// *http.Request, and then calls [Request.Next] to invoke the rest of the chain.
// Returning without calling Next short-circuits the pipeline — useful for cache
// hits or fast-fail validation. Because Next can be called more than once, a
// policy can implement retries by rewinding the body with [Request.RewindBody]
// between attempts.
//
// The design intentionally leans on the standard library: requests and responses
// are net/http types, and *http.Client satisfies [Transporter] directly (or
// through the thin adapter in package transport). This package adds the
// composition seam, not a replacement for net/http.
//
// # Redirect handling
//
// When an *http.Client is passed directly to [New] or [NewStaged], the pipeline
// wraps a shallow copy of it (leaving the caller's client untouched) so
// cross-origin redirects (including effective Host shifts) clear req.Host and
// strip non-message headers (credentials, cookies, Referer, custom headers),
// and redirects from https to a non-https scheme are refused. Note that a
// 307/308 redirect to another https origin still delivers the request body
// unless stopped in CheckRedirect, and three cases fall outside this wrapper:
// (1) a custom [Transporter] that wraps its own *http.Client, (2) credentials
// added by an http.RoundTripper below http.Client, and (3) cookies managed by
// an http.Client.Jar — when a caller configures a Jar, net/http attaches
// matching jar cookies after CheckRedirect per RFC 6265 (only request-header
// Cookie values are stripped, though clearing req.Host off-origin prevents
// virtual-host cookie leakage on scheme-relative redirects).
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
