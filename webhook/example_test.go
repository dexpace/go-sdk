// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package webhook_test

import (
	"fmt"
	"strconv"
	"time"

	"github.com/dexpace/go-sdk/webhook"
)

func ExampleVerifier_Verify() {
	secret := []byte("shared-secret")
	payload := []byte(`{"event":"ping"}`)

	// The sender computes the signature over the payload with the shared secret.
	signature := webhook.Sign(secret, payload)

	// The receiver verifies the payload against the signature.
	verifier := webhook.NewVerifier(secret)
	err := verifier.Verify(payload, signature)

	fmt.Println(err == nil)
	// Output:
	// true
}

func ExampleVerifier_VerifyTimestamp() {
	secret := []byte("shared-secret")
	body := []byte(`{"event":"ping"}`)

	// The sender signs "<unix>.<body>" and sends the timestamp in a header.
	header := "1700000000"
	signature := webhook.Sign(secret, []byte(header+"."+string(body)))

	// The receiver parses the header. Pass time.Now() as now; it is fixed here.
	unix, err := strconv.ParseInt(header, 10, 64)
	if err != nil {
		fmt.Println(err)
		return
	}
	timestamp := time.Unix(unix, 0)
	now := timestamp.Add(time.Minute)

	verifier := webhook.NewVerifier(secret)
	fmt.Println(verifier.VerifyTimestamp(body, timestamp, now, signature))
	fmt.Println(verifier.VerifyTimestamp(body, timestamp, now.Add(time.Hour), signature))
	// Output:
	// <nil>
	// webhook: timestamp outside tolerance
}
