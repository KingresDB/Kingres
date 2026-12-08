// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"context"
	"net/http"
	"testing"
)

// A call of the table that no branch of ServeHTTP and no entry of handled answers used to end in an empty 200 (the default branch wrote nothing), which the peer client
// read as "the answer is not valid: unexpected end of JSON input" (POST /atomicvis/call). Every call of the table is answered by code of its own or by Backend.Handle.
func TestEveryCallOfTheTableHasAnAnswer(t *testing.T) {
	own := map[string]bool{
		"GET /state": true, "GET /leader": true, "GET /revoked": true, "GET /resources": true, "GET /metrics": true, "GET /logs": true,
		"POST /exec": true, "POST /forward": true, "POST /forward-stream": true, "POST /upgrade/receive": true, "POST /gather": true, "POST /gather-authorize": true,
	}
	for key, policy := range Calls {
		if policy == Bootstrap || own[key] || handled[key] {
			continue
		}
		t.Errorf("%s is in the table but is neither handled by Backend.Handle nor answered by ServeHTTP itself", key)
	}
}

// The answer of the internal call of the atomic visibility reaches the backend and carries its body.
func TestTheAtomicVisibilityCallIsHandledAndAnswersWithABody(t *testing.T) {
	be := Backend{
		Leader: func() string { return "s1" },
		Handle: func(_ context.Context, key, _ string, _ []byte) (any, error) {
			if key != "POST /atomicvis/call" {
				t.Errorf("the backend got %q", key)
			}
			return map[string]any{}, nil
		},
	}
	w := heldBackRequest(New(fakeVerifier{peer: "s1"}, be, nil, nil), http.MethodPost, "/atomicvis/call")
	if w.Code != 200 || w.Body.Len() == 0 {
		t.Errorf("POST /atomicvis/call: %d, body %q", w.Code, w.Body.String())
	}
}
