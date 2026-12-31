// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package webhook_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dexpace/go-sdk/webhook"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	payload := []byte(`{"event":"ping"}`)
	sig := webhook.Sign(secret, payload)

	v := webhook.NewVerifier(secret)
	if err := v.Verify(payload, sig); err != nil {
		t.Fatalf("Verify of a valid signature: %v", err)
	}

	if err := v.Verify([]byte(`{"event":"pong"}`), sig); !errors.Is(err, webhook.ErrSignatureMismatch) {
		t.Fatalf("tampered payload err = %v, want ErrSignatureMismatch", err)
	}
}

func TestVerifyWrongSecret(t *testing.T) {
	t.Parallel()

	payload := []byte("body")
	sig := webhook.Sign([]byte("right"), payload)
	v := webhook.NewVerifier([]byte("wrong"))
	if err := v.Verify(payload, sig); !errors.Is(err, webhook.ErrSignatureMismatch) {
		t.Fatalf("wrong secret err = %v, want ErrSignatureMismatch", err)
	}
}

func TestVerifyBadHex(t *testing.T) {
	t.Parallel()

	v := webhook.NewVerifier([]byte("s"))
	if err := v.Verify([]byte("body"), "not-hex!!"); !errors.Is(err, webhook.ErrSignatureMismatch) {
		t.Fatalf("bad hex err = %v, want ErrSignatureMismatch (no panic)", err)
	}
}

func TestVerifyTimestampWithinTolerance(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	body := []byte("payload")
	ts := time.Unix(1_700_000_000, 0)
	sig := webhook.Sign(secret, []byte("1700000000."+string(body)))

	v := webhook.NewVerifier(secret)
	if err := v.VerifyTimestamp(body, ts, ts, sig); err != nil {
		t.Fatalf("VerifyTimestamp within tolerance: %v", err)
	}
}

func TestVerifyTimestampOutsideTolerance(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	body := []byte("payload")
	ts := time.Unix(1_700_000_000, 0)
	sig := webhook.Sign(secret, []byte("1700000000."+string(body)))
	v := webhook.NewVerifier(secret)

	if err := v.VerifyTimestamp(body, ts, ts.Add(10*time.Minute), sig); !errors.Is(err, webhook.ErrTimestampOutsideTolerance) {
		t.Fatalf("stale err = %v, want ErrTimestampOutsideTolerance", err)
	}
	if err := v.VerifyTimestamp(body, ts, ts.Add(-10*time.Minute), sig); !errors.Is(err, webhook.ErrTimestampOutsideTolerance) {
		t.Fatalf("future err = %v, want ErrTimestampOutsideTolerance", err)
	}
}

func TestVerifyTimestampZeroToleranceSkipsWindow(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	body := []byte("payload")
	ts := time.Unix(1_700_000_000, 0)
	sig := webhook.Sign(secret, []byte("1700000000."+string(body)))

	v := webhook.NewVerifier(secret, webhook.WithTolerance(0))
	if err := v.VerifyTimestamp(body, ts, ts.Add(48*time.Hour), sig); err != nil {
		t.Fatalf("zero tolerance should skip the window: %v", err)
	}
}

func TestVerifyTimestampSignatureMismatch(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	ts := time.Unix(1_700_000_000, 0)
	sig := webhook.Sign(secret, []byte("1700000000.other"))

	v := webhook.NewVerifier(secret)
	if err := v.VerifyTimestamp([]byte("payload"), ts, ts, sig); !errors.Is(err, webhook.ErrSignatureMismatch) {
		t.Fatalf("err = %v, want ErrSignatureMismatch", err)
	}
}

func TestSignKnownVector(t *testing.T) {
	t.Parallel()

	// Canonical HMAC-SHA256 test vector:
	// HMAC-SHA256("key", "The quick brown fox jumps over the lazy dog").
	const want = "f7bc83f430538424b13298e6aa6fb143ef4d59a14946175997479dbc2d1a3cd8"
	got := webhook.Sign([]byte("key"), []byte("The quick brown fox jumps over the lazy dog"))
	if got != want {
		t.Fatalf("Sign known vector = %q, want %q", got, want)
	}
}

func TestSignOutputFormat(t *testing.T) {
	t.Parallel()

	sig := webhook.Sign([]byte("secret"), []byte("payload"))
	if len(sig) != 64 {
		t.Fatalf("Sign length = %d, want 64 hex chars", len(sig))
	}
	if sig != strings.ToLower(sig) {
		t.Fatalf("Sign output %q is not lowercase hex", sig)
	}
}

func TestVerifyMalformedSignature(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	payload := []byte("payload")
	valid := webhook.Sign(secret, payload)

	cases := []struct {
		name string
		sig  string
	}{
		{name: "empty", sig: ""},
		{name: "truncated", sig: valid[:8]},
		{name: "trailing byte", sig: valid + "00"},
		{name: "trailing non-hex", sig: valid + "zz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			v := webhook.NewVerifier(secret)
			if err := v.Verify(payload, tc.sig); !errors.Is(err, webhook.ErrSignatureMismatch) {
				t.Fatalf("Verify(%q) err = %v, want ErrSignatureMismatch", tc.sig, err)
			}
		})
	}
}

func TestVerifyUppercaseHex(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	payload := []byte("payload")
	sig := strings.ToUpper(webhook.Sign(secret, payload))

	if err := webhook.NewVerifier(secret).Verify(payload, sig); err != nil {
		t.Fatalf("Verify of an uppercase signature: %v", err)
	}
}

func TestVerifyTimestampWindow(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	body := []byte("payload")
	ts := time.Unix(1_700_000_000, 0)
	hour := []webhook.Option{webhook.WithTolerance(time.Hour)}

	cases := []struct {
		name string
		opts []webhook.Option
		ts   time.Time
		now  time.Time
		want error
	}{
		{name: "default stale at limit", ts: ts, now: ts.Add(5 * time.Minute)},
		{name: "default stale past limit", ts: ts, now: ts.Add(5*time.Minute + 1), want: webhook.ErrTimestampOutsideTolerance},
		{name: "default future at limit", ts: ts, now: ts.Add(-5 * time.Minute)},
		{name: "default future past limit", ts: ts, now: ts.Add(-5*time.Minute - 1), want: webhook.ErrTimestampOutsideTolerance},
		{name: "custom at limit", opts: hour, ts: ts, now: ts.Add(time.Hour)},
		{name: "custom past limit", opts: hour, ts: ts, now: ts.Add(time.Hour + 1), want: webhook.ErrTimestampOutsideTolerance},
		{name: "negative tolerance skips window", opts: []webhook.Option{webhook.WithTolerance(-1)}, ts: ts, now: ts.Add(48 * time.Hour)},
		// Both are more than the longest Duration (about 292 years) ahead of now.
		{name: "milliseconds read as seconds", ts: time.Unix(1_700_000_000_000, 0), now: ts, want: webhook.ErrTimestampOutsideTolerance},
		{name: "zero now", ts: ts, now: time.Time{}, want: webhook.ErrTimestampOutsideTolerance},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			v := webhook.NewVerifier(secret, tc.opts...)
			sig := webhook.Sign(secret, fmt.Appendf(nil, "%d.%s", tc.ts.Unix(), body))
			if err := v.VerifyTimestamp(body, tc.ts, tc.now, sig); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestVerifyTimestampChecksWindowBeforeSignature(t *testing.T) {
	t.Parallel()

	ts := time.Unix(1_700_000_000, 0)
	v := webhook.NewVerifier([]byte("s3cr3t"))
	err := v.VerifyTimestamp([]byte("payload"), ts, ts.Add(time.Hour), "00")
	if !errors.Is(err, webhook.ErrTimestampOutsideTolerance) {
		t.Fatalf("err = %v, want ErrTimestampOutsideTolerance", err)
	}
}

func TestNewVerifierPanicsOnEmptySecret(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		secret []byte
	}{
		{name: "nil", secret: nil},
		{name: "empty", secret: []byte{}},
		{name: "zero bytes", secret: make([]byte, 32)},
		{name: "zero bytes past the HMAC block size", secret: make([]byte, 65)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				if recover() == nil {
					t.Fatal("expected panic for empty secret")
				}
			}()
			_ = webhook.NewVerifier(tc.secret)
		})
	}
}

func TestNewVerifierAcceptsSecretWithZeroBytes(t *testing.T) {
	t.Parallel()

	secret := []byte("\x00s3\x00cr3t\x00")
	payload := []byte("payload")
	if err := webhook.NewVerifier(secret).Verify(payload, webhook.Sign(secret, payload)); err != nil {
		t.Fatalf("Verify with zero bytes in the secret: %v", err)
	}
}

func TestNewVerifierCopiesSecret(t *testing.T) {
	t.Parallel()

	secret := []byte("s3cr3t")
	payload := []byte("payload")
	sig := webhook.Sign(secret, payload)

	v := webhook.NewVerifier(secret)
	clear(secret)
	if err := v.Verify(payload, sig); err != nil {
		t.Fatalf("Verify after the caller cleared its secret: %v", err)
	}
}

func TestVerifierWithoutSecretRejectsSignatures(t *testing.T) {
	t.Parallel()

	body := []byte("payload")
	ts := time.Unix(1_700_000_000, 0)
	tsSig := webhook.Sign(nil, []byte("1700000000."+string(body)))

	var v webhook.Verifier
	if err := v.Verify(body, webhook.Sign(nil, body)); !errors.Is(err, webhook.ErrSignatureMismatch) {
		t.Errorf("Verify err = %v, want ErrSignatureMismatch", err)
	}
	if err := v.VerifyTimestamp(body, ts, ts, tsSig); !errors.Is(err, webhook.ErrSignatureMismatch) {
		t.Errorf("VerifyTimestamp err = %v, want ErrSignatureMismatch", err)
	}

	// With a window set, the missing secret still wins over a stale timestamp.
	webhook.WithTolerance(time.Minute)(&v)
	if err := v.VerifyTimestamp(body, ts, ts.Add(time.Hour), tsSig); !errors.Is(err, webhook.ErrSignatureMismatch) {
		t.Errorf("VerifyTimestamp with a stale timestamp err = %v, want ErrSignatureMismatch", err)
	}
}
