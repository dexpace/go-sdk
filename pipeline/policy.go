// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package pipeline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
)

// Transporter is the terminal stage of a [Pipeline]: it sends an HTTP request
// over the wire and returns the response. It is the narrowest possible seam —
// a single method mirroring http.Client.Do — so that any HTTP client can plug
// in. Package transport provides the default net/http-backed implementation.
type Transporter interface {
	Do(req *http.Request) (*http.Response, error)
}

// Policy observes or mutates a request as it flows through a [Pipeline] and then
// hands control downstream by calling [Request.Next]. Implementations must be
// safe for concurrent use, since one Policy instance serves every request that
// runs through the pipeline it belongs to.
type Policy interface {
	Do(req *Request) (*http.Response, error)
}

// PolicyFunc adapts an ordinary function to the [Policy] interface.
type PolicyFunc func(req *Request) (*http.Response, error)

// Do calls f(req). It implements [Policy].
func (f PolicyFunc) Do(req *Request) (*http.Response, error) { return f(req) }

// callState tracks per-call state shared across all [Request] frames created
// during one [Pipeline.Do] call.
type callState struct {
	// unclosedBody is the request body not yet handed to the terminal
	// Transporter. Pipeline.Do closes it on return so early failures and
	// short-circuits match http.Client.Do's guarantee.
	unclosedBody io.ReadCloser
}

func (s *callState) closeBody() {
	if s == nil {
		return
	}
	closeRequestBody(s.unclosedBody)
	s.unclosedBody = nil
}

func closeRequestBody(body io.ReadCloser) {
	if body == nil || body == http.NoBody {
		return
	}
	_ = body.Close()
}

func sameBody(a, b io.ReadCloser) bool {
	if a == nil || b == nil {
		return a == b
	}
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	return va.Type() == vb.Type() && va.Comparable() && vb.Comparable() && a == b
}

// Request carries an *http.Request through the policy chain. It is created by
// [Pipeline.Do] and threaded into each [Policy]. A policy advances the chain
// with [Request.Next] and may call it repeatedly — the retry and Digest auth
// policies rely on this. Each call to Next gives the downstream chain an
// isolated copy of the request and its values; repeat calls also close the
// previous response body and rewind the request body unless [Request.RewindBody]
// was already called since the last Next.
//
// A Request is not safe for concurrent use; it belongs to the single goroutine
// driving one HTTP call.
type Request struct {
	req      *http.Request
	policies []Policy
	values   map[any]any
	call     *callState
	called   bool
	lastResp *http.Response
	rewound  bool
}

// Raw returns this policy frame's *http.Request. Policies mutate the request
// (set headers, adjust the URL, swap the body) directly through this handle;
// mutations affect only this frame and downstream copies, never the caller's
// request or sibling retry attempts.
func (r *Request) Raw() *http.Request { return r.req }

// SetContext replaces the underlying request's context. Policies use it to enrich
// the request context — for example, the tracing policy propagates the active
// span so downstream policies and nested spans can find it. A nil context is
// ignored.
func (r *Request) SetContext(ctx context.Context) {
	if ctx == nil {
		return
	}
	r.req = r.req.WithContext(ctx)
}

// Next invokes the next policy in the chain with an isolated copy of the
// request (its Header, URL, TransferEncoding, and pipeline values) and returns
// its result. The terminal policy performs the transport round-trip.
//
// Calling Next more than once re-runs every downstream policy from scratch
// against a fresh copy of this frame's request (used to implement retries and
// challenge-response auth). On a repeat call, Next first closes the previous
// response's Body (if still non-nil and not [http.NoBody]), then rewinds the
// request body with [Request.RewindBody] unless RewindBody has already
// succeeded since the previous Next. If rewinding fails, the previous response
// has already been closed and Next returns the rewind error without invoking
// downstream policies. A policy that closes a response body itself before
// calling Next again should set resp.Body = nil so Next does not close it a
// second time.
//
// If a downstream policy or the transport returns a nil response with a nil
// error, Next returns an error naming its concrete type. If it returns a
// response with a nil Body, Next replaces Body with [http.NoBody].
func (r *Request) Next() (*http.Response, error) {
	if r.called {
		r.closeLastResponse()
	}
	if len(r.policies) == 0 {
		return nil, errors.New("pipeline: Next called with no remaining policies (a policy must terminate the chain)")
	}
	if r.called && !r.rewound {
		if err := r.RewindBody(); err != nil {
			return nil, err
		}
	}
	r.called = true
	r.rewound = false

	next := r.policies[0]
	var values map[any]any
	if len(r.values) > 0 {
		values = maps.Clone(r.values)
	}
	child := &Request{
		req:      cloneRequest(r.req),
		policies: r.policies[1:],
		values:   values,
		call:     r.call,
	}
	resp, err := next.Do(child)
	if resp == nil && err == nil {
		return nil, missingResponseError(next)
	}
	if resp != nil {
		if resp.Body == nil {
			resp.Body = http.NoBody
		}
		r.lastResp = resp
	}
	return resp, err
}

func (r *Request) closeLastResponse() {
	if r.lastResp == nil {
		return
	}
	body := r.lastResp.Body
	r.lastResp = nil
	if body != nil && body != http.NoBody {
		_ = body.Close()
	}
}

func missingResponseError(p Policy) error {
	if tp, ok := p.(transportPolicy); ok {
		return fmt.Errorf("pipeline: transport %T returned nil response with nil error", tp.transport)
	}
	return fmt.Errorf("pipeline: policy %T returned nil response with nil error", p)
}

// cloneRequest returns a copy of src that a downstream policy or retry attempt
// can mutate without affecting the caller's request or sibling attempts.
//
// It intentionally avoids http.Request.Clone so that Trailer is shared:
// net/http allows callers to populate Trailer values while streaming Body.
func cloneRequest(src *http.Request) *http.Request {
	dst := new(http.Request)
	*dst = *src
	if src.URL != nil {
		u := *src.URL
		if src.URL.User != nil {
			user := *src.URL.User
			u.User = &user
		}
		dst.URL = &u
	}
	if src.Header != nil {
		dst.Header = src.Header.Clone()
	} else {
		dst.Header = make(http.Header)
	}
	dst.TransferEncoding = slices.Clone(src.TransferEncoding)
	return dst
}

// RewindBody resets this frame's request body to the beginning so the request
// can be sent again. It relies on http.Request.GetBody, which net/http populates
// automatically for the common in-memory body types (bytes.Reader,
// bytes.Buffer, strings.Reader). It is a no-op for bodyless requests.
//
// Repeat calls to [Request.Next] rewind automatically, so policies only need to
// call RewindBody explicitly when they want to check replayability or rewind
// before discarding a response or sleeping; a subsequent Next will not call
// GetBody a second time.
//
// It returns an error when the body cannot be replayed; callers that need
// retryable streaming bodies must buffer them and set GetBody themselves.
func (r *Request) RewindBody() error {
	raw := r.req
	if raw.Body == nil || raw.Body == http.NoBody {
		r.rewound = true
		return nil
	}
	if raw.GetBody == nil {
		return errors.New("pipeline: request body is not replayable (GetBody is nil); buffer the body before sending if retries are needed")
	}
	body, err := raw.GetBody()
	if err != nil {
		return fmt.Errorf("pipeline: rewind body: %w", err)
	}
	if r.call != nil {
		if prev := r.call.unclosedBody; prev != nil && !sameBody(prev, body) {
			closeRequestBody(prev)
		}
		r.call.unclosedBody = body
	}
	raw.Body = body
	r.rewound = true
	return nil
}

// SetValue stores a value on this request frame for downstream policies to read
// with [Request.Value]. Each [Request.Next] clones the values map, so setting a
// value never affects upstream frames or sibling retry attempts. Use an
// unexported key type to avoid collisions between packages, mirroring the
// convention for context values.
func (r *Request) SetValue(key, value any) {
	if r.values == nil {
		r.values = make(map[any]any)
	}
	r.values[key] = value
}

// Value returns the value previously stored under key, or nil if absent.
func (r *Request) Value(key any) any {
	if r.values == nil {
		return nil
	}
	return r.values[key]
}
