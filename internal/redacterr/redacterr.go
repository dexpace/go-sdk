// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

// Package redacterr redacts URLs inside *url.Error values (including wrapped
// errors and multi-errors) so query secrets and userinfo never leak through
// error text, logs, or traces while preserving error types, Op, Unwrap chains,
// and net.Error Timeout/Temporary semantics.
package redacterr

import (
	"cmp"
	"errors"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/dexpace/go-sdk/redact"
)

// maxUnwrapDepth bounds error-tree traversal so a cyclic custom Unwrap method
// cannot exhaust the stack.
const maxUnwrapDepth = 64

type urlPair struct {
	orig     string
	redacted string
}

type redactResult struct {
	err     error
	pairs   []urlPair
	changed bool
}

type redactedError struct {
	msg    string
	unwrap []error
}

func (e *redactedError) Error() string   { return e.msg }
func (e *redactedError) Unwrap() []error { return e.unwrap }

// Error returns err with every *url.Error URL in its error tree redacted using
// [URLString]. Direct *url.Error values stay *url.Error with Op, Unwrap,
// Timeout, and Temporary preserved. Multi-errors from errors.Join are rebuilt
// with redacted children. Wrapped or custom errors (including those exposing
// *url.Error via As) have their message redacted while keeping both the
// redacted *url.Error values (in original DFS order, reached first by
// errors.As) and the original error chain reachable via Unwrap.
//
// If err is nil or contains no URL that changes under redaction, err is
// returned untouched.
func Error(err error) error {
	return redactError(err, 0).err
}

// URLString redacts raw using default-deny URL redaction (userinfo stripped and
// query values replaced with "REDACTED"). If raw cannot be parsed by
// [url.Parse], it falls back to stripping userinfo from any authority and
// replacing any query or fragment body with "REDACTED" so malformed URLs still
// cannot leak credentials.
func URLString(raw string) string {
	// Fast path: without '@', '?', or '#', a URL cannot carry userinfo, query
	// parameters, or a fragment.
	if raw == "" || !strings.ContainsAny(raw, "@?#") {
		return raw
	}
	if u, err := url.Parse(raw); err == nil {
		return redact.Default.URL(u)
	}
	return redactMalformedURL(raw)
}

func redactMalformedURL(raw string) string {
	s := raw
	var query, frag string
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
		frag = "#REDACTED"
	}
	if i := strings.IndexByte(s, '?'); i >= 0 {
		s = s[:i]
		query = "?REDACTED"
	}
	return stripUserinfo(s) + query + frag
}

// stripUserinfo removes any "user[:pass]@" prefix from the authority segment of
// a URL string that has already had its query and fragment stripped.
func stripUserinfo(s string) string {
	var authStart int
	switch {
	case strings.HasPrefix(s, "//"):
		authStart = 2
	case strings.HasPrefix(s, "/"):
		return s
	default:
		if idx := strings.Index(s, "://"); idx >= 0 {
			if strings.IndexByte(s[:idx], '/') >= 0 {
				return s
			}
			authStart = idx + 3
		}
	}
	authEnd := len(s)
	if slash := strings.IndexByte(s[authStart:], '/'); slash >= 0 {
		authEnd = authStart + slash
	}
	auth := s[authStart:authEnd]
	if at := strings.LastIndexByte(auth, '@'); at >= 0 {
		return s[:authStart] + auth[at+1:] + s[authEnd:]
	}
	return s
}

func redactError(err error, depth int) redactResult {
	if err == nil || depth >= maxUnwrapDepth {
		return redactResult{err: err}
	}
	if _, ok := err.(*redactedError); ok { //nolint:errorlint // idempotency check for already-redacted wrapper
		return redactResult{err: err}
	}
	if ue, ok := err.(*url.Error); ok { //nolint:errorlint // inspecting exact concrete error node while traversing unwrap tree
		return redactURLError(ue, depth)
	}
	if _, hasAs := err.(interface{ As(any) bool }); !hasAs {
		if multi, ok := err.(interface{ Unwrap() []error }); ok {
			children := multi.Unwrap()
			if len(children) == 0 {
				return redactResult{err: err}
			}
			redacted, pairs, changed := redactChildren(children, depth)
			if !changed {
				return redactResult{err: err}
			}
			if isErrorsJoin(err) {
				return redactResult{err: errors.Join(redacted...), pairs: pairs, changed: true}
			}
			unwrap := make([]error, 0, len(redacted)+1)
			for _, rc := range redacted {
				if rc != nil {
					unwrap = append(unwrap, rc)
				}
			}
			unwrap = append(unwrap, err)
			return redactResult{
				err: &redactedError{
					msg:    replaceURLs(err.Error(), pairs),
					unwrap: unwrap,
				},
				pairs:   pairs,
				changed: true,
			}
		}
	}

	var col urlCollector
	collectURLErrors(err, depth, &col)
	if !col.changed {
		return redactResult{err: err}
	}
	unwrap := make([]error, 0, len(col.ues)+1)
	unwrap = append(unwrap, col.ues...)
	unwrap = append(unwrap, err)
	return redactResult{
		err: &redactedError{
			msg:    replaceURLs(err.Error(), col.pairs),
			unwrap: unwrap,
		},
		pairs:   col.pairs,
		changed: true,
	}
}

func redactURLError(ue *url.Error, depth int) redactResult {
	if ue == nil {
		return redactResult{err: ue}
	}
	redactedURL := URLString(ue.URL)
	inner := redactError(ue.Err, depth+1)
	urlChanged := redactedURL != ue.URL
	if !urlChanged && !inner.changed {
		return redactResult{err: ue}
	}
	pairs := inner.pairs
	if urlChanged && ue.URL != "" {
		pairs = append(pairs, urlPair{orig: ue.URL, redacted: redactedURL})
	}
	return redactResult{
		err: &url.Error{
			Op:  ue.Op,
			URL: redactedURL,
			Err: inner.err,
		},
		pairs:   pairs,
		changed: true,
	}
}

func redactChildren(children []error, depth int) ([]error, []urlPair, bool) {
	var (
		redacted   []error
		pairs      []urlPair
		anyChanged bool
	)
	for i, child := range children {
		res := redactError(child, depth+1)
		if res.changed {
			if !anyChanged {
				anyChanged = true
				redacted = make([]error, len(children))
				copy(redacted, children[:i])
			}
			redacted[i] = res.err
			pairs = append(pairs, res.pairs...)
		} else if anyChanged {
			redacted[i] = child
		}
	}
	return redacted, pairs, anyChanged
}

// isErrorsJoin reports whether err is a genuine *errors.joinError created by
// errors.Join (as opposed to fmt.Errorf with multiple %w verbs or a custom
// multi-error type whose concrete type and Is/As methods must be preserved).
// Called only on the multi-error slow path so there is no package init work.
func isErrorsJoin(err error) bool {
	return reflect.TypeOf(err) == reflect.TypeOf(errors.Join(err))
}

// urlCollector accumulates top-level *url.Error nodes in exact DFS order while
// avoiding slice allocation for the common single-clean-*url.Error case.
type urlCollector struct {
	singleClean error
	ues         []error
	pairs       []urlPair
	changed     bool
}

func (c *urlCollector) record(res redactResult) {
	if res.err == nil {
		return
	}
	if res.changed {
		c.changed = true
		c.pairs = append(c.pairs, res.pairs...)
	}
	if !c.changed && c.singleClean == nil && len(c.ues) == 0 {
		c.singleClean = res.err
		return
	}
	if c.singleClean != nil {
		c.ues = append(c.ues, c.singleClean)
		c.singleClean = nil
	}
	c.ues = append(c.ues, res.err)
}

// collectURLErrors walks the error tree rooted at err to collect every
// top-level *url.Error (whether reached via As or via Unwrap) in DFS order
// along with all URL replacements needed to sanitize outer error messages.
func collectURLErrors(err error, depth int, col *urlCollector) {
	if err == nil || depth >= maxUnwrapDepth {
		return
	}
	if _, ok := err.(*redactedError); ok { //nolint:errorlint // already-redacted subtree
		return
	}
	var asUE *url.Error
	if asErr, ok := err.(interface{ As(any) bool }); ok {
		var ue *url.Error
		if asErr.As(&ue) && ue != nil {
			asUE = ue
			col.record(redactURLError(ue, depth+1))
		}
	}
	switch u := err.(type) { //nolint:errorlint // traversing exact unwrap tree nodes
	case interface{ Unwrap() error }:
		visitChild(u.Unwrap(), depth+1, asUE, col)
	case interface{ Unwrap() []error }:
		for _, child := range u.Unwrap() {
			visitChild(child, depth+1, asUE, col)
		}
	}
}

func visitChild(child error, depth int, skipUE *url.Error, col *urlCollector) {
	if child == nil || depth >= maxUnwrapDepth {
		return
	}
	if _, ok := child.(*redactedError); ok { //nolint:errorlint // already-redacted subtree
		return
	}
	if ue, ok := child.(*url.Error); ok { //nolint:errorlint // inspecting exact concrete error node while traversing unwrap tree
		if ue == nil || ue == skipUE {
			return
		}
		col.record(redactURLError(ue, depth))
		return
	}
	collectURLErrors(child, depth, col)
}

func replaceURLs(msg string, pairs []urlPair) string {
	if len(pairs) == 0 {
		return msg
	}
	type replacement struct {
		old string
		new string
	}
	// Each URL may appear both Go-quoted (from (*url.Error).Error's %q) and
	// unquoted (from a custom wrapper formatting ue.URL with %s). Sorting
	// longest-old-first ensures a shorter URL never partially clobbers a longer
	// one sharing the same prefix.
	reps := make([]replacement, 0, len(pairs)*2)
	for _, p := range pairs {
		if p.orig == "" || p.orig == p.redacted {
			continue
		}
		reps = append(reps,
			replacement{old: strconv.Quote(p.orig), new: strconv.Quote(p.redacted)},
			replacement{old: p.orig, new: p.redacted},
		)
	}
	if len(reps) == 0 {
		return msg
	}
	slices.SortStableFunc(reps, func(a, b replacement) int {
		return cmp.Compare(len(b.old), len(a.old))
	})
	oldnew := make([]string, 0, len(reps)*2)
	for _, r := range reps {
		oldnew = append(oldnew, r.old, r.new)
	}
	return strings.NewReplacer(oldnew...).Replace(msg)
}
