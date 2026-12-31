// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package webhook

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"time"
)

// defaultTolerance is the clock skew VerifyTimestamp allows unless overridden.
const defaultTolerance = 5 * time.Minute

// ErrSignatureMismatch is returned when a signature does not match the payload or
// is not valid hex, and for every signature when the [Verifier] has no secret.
var ErrSignatureMismatch = errors.New("webhook: signature mismatch")

// ErrTimestampOutsideTolerance is returned when a timestamped payload is outside
// the verifier's tolerance window.
var ErrTimestampOutsideTolerance = errors.New("webhook: timestamp outside tolerance")

// Sign returns the lowercase hex-encoded HMAC-SHA256 of payload keyed by secret.
// It does not check secret: anyone can compute a signature made with an empty one.
func Sign(secret, payload []byte) string {
	return hex.EncodeToString(mac(secret, payload))
}

func mac(secret, payload []byte) []byte {
	h := hmac.New(sha256.New, secret)
	h.Write(payload)
	return h.Sum(nil)
}

// Verifier verifies HMAC-SHA256 webhook signatures. Build one with [NewVerifier];
// it is safe for concurrent use. A zero-value Verifier has no secret and rejects
// every signature with [ErrSignatureMismatch].
type Verifier struct {
	secret    []byte
	tolerance time.Duration
}

// Option configures a [Verifier].
type Option func(*Verifier)

// WithTolerance sets the allowed clock skew for [Verifier.VerifyTimestamp]. The
// default is five minutes.
//
// WARNING: a value <= 0 DISABLES the timestamp check entirely (it does not make
// it stricter), so the verifier will accept any timestamp. Use a positive
// duration to keep replay protection.
func WithTolerance(d time.Duration) Option {
	return func(v *Verifier) { v.tolerance = d }
}

// NewVerifier returns a Verifier keyed by a copy of secret, so mutating secret
// after construction does not affect verification. It panics if secret is empty or
// holds only zero bytes, which is a programming error: check a secret that comes
// from configuration before passing it.
func NewVerifier(secret []byte, opts ...Option) *Verifier {
	// HMAC-SHA256 pads a key to 64 bytes with zeros, so a buffer of up to 64 zero
	// bytes that was never filled is the same key as an empty secret. A longer one is
	// a different key, but just as easy to guess.
	if len(bytes.Trim(secret, "\x00")) == 0 {
		panic("webhook: NewVerifier requires a non-empty, non-zero secret")
	}
	v := &Verifier{secret: bytes.Clone(secret), tolerance: defaultTolerance}
	for _, opt := range opts {
		opt(v)
	}
	return v
}

// Verify reports whether sigHex is a valid hex-encoded HMAC-SHA256 signature of
// payload, compared in constant time. It returns nil on a match and
// [ErrSignatureMismatch] otherwise, including when sigHex is not valid hex or v
// has no secret.
func (v *Verifier) Verify(payload []byte, sigHex string) error {
	if len(v.secret) == 0 {
		return ErrSignatureMismatch
	}
	return verifyMAC(mac(v.secret, payload), sigHex)
}

// VerifyTimestamp verifies the common scheme in which the signed payload is the
// Unix timestamp, a ".", and the body. If v has no secret it returns
// [ErrSignatureMismatch]. Otherwise it first checks that timestamp is within the
// configured tolerance of now (unless the tolerance is <= 0) and returns
// [ErrTimestampOutsideTolerance] if it is not, whether or not sigHex is valid. It
// then verifies sigHex against "<unix>." + body and returns ErrSignatureMismatch
// if it does not match.
//
// The signed timestamp is in whole seconds. If a sender signs Unix milliseconds,
// check the window in the caller and pass the signed payload to [Verifier.Verify].
func (v *Verifier) VerifyTimestamp(body []byte, timestamp, now time.Time, sigHex string) error {
	if len(v.secret) == 0 {
		return ErrSignatureMismatch
	}
	// Sub saturates at the minimum Duration for a far-future timestamp. Abs handles
	// that value; negating it would overflow and pass the check.
	if v.tolerance > 0 && now.Sub(timestamp).Abs() > v.tolerance {
		return ErrTimestampOutsideTolerance
	}
	h := hmac.New(sha256.New, v.secret)
	h.Write([]byte(strconv.FormatInt(timestamp.Unix(), 10)))
	h.Write([]byte{'.'})
	h.Write(body)
	return verifyMAC(h.Sum(nil), sigHex)
}

// verifyMAC compares the hex signature sigHex against the already-computed MAC in
// constant time. Invalid hex maps to ErrSignatureMismatch (no leak).
func verifyMAC(expected []byte, sigHex string) error {
	provided, err := hex.DecodeString(sigHex)
	if err != nil {
		return ErrSignatureMismatch
	}
	if !hmac.Equal(provided, expected) {
		return ErrSignatureMismatch
	}
	return nil
}
