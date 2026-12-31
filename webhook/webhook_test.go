// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package webhook_test

import (
	"errors"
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

func TestNewVerifierPanicsOnEmptySecret(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		secret []byte
	}{
		{name: "nil", secret: nil},
		{name: "empty", secret: []byte{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("expected panic for empty secret")
				}
				msg, ok := r.(string)
				if !ok || !strings.Contains(msg, "non-empty secret") {
					t.Fatalf("panic = %v, want message mentioning non-empty secret", r)
				}
			}()
			_ = webhook.NewVerifier(tc.secret)
		})
	}

	t.Run("nil with options", func(t *testing.T) {
		t.Parallel()

		optCalled := false
		spy := func(*webhook.Verifier) {
			optCalled = true
		}

		defer func() {
			r := recover()
			if optCalled {
				t.Error("option was invoked despite empty secret")
			}
			if r == nil {
				t.Fatal("expected panic for empty secret")
			}
			msg, ok := r.(string)
			if !ok || !strings.Contains(msg, "non-empty secret") {
				t.Fatalf("panic = %v, want message mentioning non-empty secret", r)
			}
		}()
		_ = webhook.NewVerifier(nil, webhook.WithTolerance(time.Minute), spy)
	})
}

func TestNewVerifierCopiesSecret(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		mutate func([]byte)
	}{
		{
			name: "overwrite",
			mutate: func(b []byte) {
				copy(b, "forged")
			},
		},
		{
			name: "clear",
			mutate: func(b []byte) {
				clear(b)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			orig := []byte("s3cr3t")
			secret := append([]byte(nil), orig...)
			body := []byte(`{"event":"payment.succeeded"}`)
			ts := time.Unix(1_700_000_000, 0)
			tsPayload := []byte("1700000000." + string(body))

			validSig := webhook.Sign(orig, body)
			validTSSig := webhook.Sign(orig, tsPayload)

			v := webhook.NewVerifier(secret)
			tc.mutate(secret)

			if err := v.Verify(body, validSig); err != nil {
				t.Fatalf("Verify with original signature after caller mutation: %v", err)
			}
			if err := v.VerifyTimestamp(body, ts, ts, validTSSig); err != nil {
				t.Fatalf("VerifyTimestamp with original signature after caller mutation: %v", err)
			}

			mutatedSig := webhook.Sign(secret, body)
			if err := v.Verify(body, mutatedSig); !errors.Is(err, webhook.ErrSignatureMismatch) {
				t.Fatalf("Verify with mutated-secret signature err = %v, want ErrSignatureMismatch", err)
			}
			mutatedTSSig := webhook.Sign(secret, tsPayload)
			if err := v.VerifyTimestamp(body, ts, ts, mutatedTSSig); !errors.Is(err, webhook.ErrSignatureMismatch) {
				t.Fatalf("VerifyTimestamp with mutated-secret signature err = %v, want ErrSignatureMismatch", err)
			}
		})
	}
}

func TestZeroVerifierRejectsSignatures(t *testing.T) {
	t.Parallel()

	body := []byte(`{"event":"payment.succeeded"}`)
	ts := time.Unix(1_700_000_000, 0)
	tsPayload := []byte("1700000000." + string(body))

	cases := []struct {
		name string
		call func(v *webhook.Verifier) error
	}{
		{
			name: "Verify with nil-key signature",
			call: func(v *webhook.Verifier) error {
				return v.Verify(body, webhook.Sign(nil, body))
			},
		},
		{
			name: "Verify with empty-slice-key signature",
			call: func(v *webhook.Verifier) error {
				return v.Verify(body, webhook.Sign([]byte{}, body))
			},
		},
		{
			name: "VerifyTimestamp with nil-key signature",
			call: func(v *webhook.Verifier) error {
				return v.VerifyTimestamp(body, ts, ts, webhook.Sign(nil, tsPayload))
			},
		},
		{
			name: "VerifyTimestamp with empty-slice-key signature",
			call: func(v *webhook.Verifier) error {
				return v.VerifyTimestamp(body, ts, ts, webhook.Sign([]byte{}, tsPayload))
			},
		},
		{
			name: "VerifyTimestamp with stale timestamp",
			call: func(v *webhook.Verifier) error {
				return v.VerifyTimestamp(body, ts, ts.Add(10*time.Minute), webhook.Sign(nil, tsPayload))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			v := &webhook.Verifier{}
			if err := tc.call(v); !errors.Is(err, webhook.ErrSignatureMismatch) {
				t.Fatalf("err = %v, want ErrSignatureMismatch", err)
			}
		})
	}
}
