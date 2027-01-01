// Copyright (c) 2026 dexpace and Omar Aljarrah.
// Licensed under the MIT License. See LICENSE in the repository root for details.

package auth_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"

	dexpace "github.com/dexpace/go-sdk"
	"github.com/dexpace/go-sdk/auth"
	"github.com/dexpace/go-sdk/pipeline"
)

// ExampleNewCachedBearerTokenPolicy installs a policy with a named identity in a
// client. The policy takes the place of dexpace.WithCredential, and cache can be
// any [auth.TokenCache], such as one on disk that outlives the process.
func ExampleNewCachedBearerTokenPolicy() {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		fmt.Println(r.Header.Get("Authorization"))
	}))
	defer srv.Close()

	cache := auth.NewInMemoryTokenCache()
	for _, tenant := range []string{"tenant-a", "tenant-b"} {
		cred := auth.StaticToken("token-of-" + tenant)
		policy := auth.NewCachedBearerTokenPolicy(cache, tenant, cred, "api")
		client := dexpace.New(
			dexpace.WithTransport(srv.Client()),
			dexpace.WithPolicyBefore(pipeline.StageAuth, policy),
		)

		req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
		if err != nil {
			panic(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			panic(err)
		}
		_ = resp.Body.Close()
	}
	// Output:
	// Bearer token-of-tenant-a
	// Bearer token-of-tenant-b
}
