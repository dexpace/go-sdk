// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package pipeline

import (
	"errors"
	"net/http"

	"github.com/dexpace/go-sdk/internal/redacterr"
	"github.com/dexpace/go-sdk/internal/redirect"
)

// Pipeline is an immutable, ordered chain of [Policy] values terminated by a
// [Transporter]. Build one with [New] and run requests through it with
// [Pipeline.Do]. The zero value is not usable.
//
// Pipeline is safe for concurrent use: it holds no per-request state, and each
// call to Do allocates a fresh [Request] to carry state through the chain.
type Pipeline struct {
	policies []Policy
}

// New builds a Pipeline that runs policies in order and finishes by handing the
// request to transport. Order is significant: an earlier policy wraps the later
// ones, so a retry policy placed before an auth policy re-authenticates on every
// attempt, whereas the reverse order signs once and retries the signed request.
//
// When transport is an *http.Client, New uses a shallow copy of it that guards
// redirects as package [github.com/dexpace/go-sdk/transport] describes. The
// caller's client is never modified, and later changes to its fields have no
// effect. Its CheckRedirect still runs, on the terms of
// [github.com/dexpace/go-sdk/transport.WithRedirectPolicy].
//
// transport must be non-nil; passing nil is a programming error and panics.
func New(transport Transporter, policies ...Policy) Pipeline {
	if transport == nil {
		panic("pipeline: New requires a non-nil Transporter")
	}
	if c, ok := transport.(*http.Client); ok && c != nil {
		transport = redirect.WrapClient(c)
	}
	all := make([]Policy, 0, len(policies)+1)
	all = append(all, policies...)
	all = append(all, transportPolicy{transport: transport})
	return Pipeline{policies: all}
}

// Do sends req through the pipeline and returns the transport's response. The
// caller owns the returned response body and must close it.
//
// Any *url.Error URL in an error returned by the terminal transport is redacted
// (default-deny: userinfo stripped and query values replaced with "REDACTED")
// as it enters the pipeline, preserving the concrete *url.Error type, Op,
// Unwrap chain, and Timeout behavior.
func (p Pipeline) Do(req *http.Request) (*http.Response, error) {
	if req == nil {
		return nil, errors.New("pipeline: Do called with a nil request")
	}
	if len(p.policies) == 0 {
		return nil, errors.New("pipeline: Do called on a zero-value Pipeline; build it with New")
	}
	r := &Request{req: req, policies: p.policies, values: make(map[any]any)}
	return r.Next()
}

// transportPolicy is the implicit terminal policy: it performs the round-trip
// and never calls Next. It redacts *url.Error URLs as transport errors enter
// the pipeline so logging, tracing, retry, error mapping, and direct callers
// never receive URL secrets in error text.
type transportPolicy struct {
	transport Transporter
}

func (t transportPolicy) Do(req *Request) (*http.Response, error) {
	resp, err := t.transport.Do(req.Raw())
	if err != nil {
		return resp, redacterr.Error(err)
	}
	return resp, nil
}
