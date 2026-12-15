// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// A request that got no answer names the server, and a request that ran out of
// time names the flag that lengthens it (the text of net/http alone is
// "Get: context deadline exceeded").
func TestNoAnswerNamesTheServerAndTheTimeoutFlag(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		<-release
		writeJSONBody(w, 200, `{"items":[]}`)
	})
	defer close(release)
	e := newEnv(t, f)
	code, _, errs := e.run("server", "list", "--request-timeout", "50ms")
	if code != ExitConnect {
		t.Fatalf("exit %d, %q", code, errs)
	}
	if !strings.Contains(errs, "no answer from "+f.srv.URL+" within 50ms (--request-timeout)") {
		t.Fatalf("timeout text: %q", errs)
	}
	if strings.Contains(errs, "Get:") {
		t.Fatalf("raw net/http text: %q", errs)
	}

	// A server that is gone.
	e.vars["KINGRES_URL"] = "http://127.0.0.1:1"
	code, _, errs = e.run("server", "list")
	if code != ExitConnect || !strings.Contains(errs, "cannot reach "+e.vars["KINGRES_URL"]+": ") || strings.Contains(errs, "Get:") {
		t.Fatalf("unreachable: %d %q", code, errs)
	}
}

// A call without a session says how to sign in.
func TestUnauthenticatedSaysHowToSignIn(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		problem(w, 401, "unauthenticated", "No valid session or token was presented.")
	})
	e := newEnv(t, f)
	code, _, errs := e.run("server", "list")
	if code != ExitAuth || !strings.Contains(errs, "remedy: sign in with 'kingres-cli login --url") {
		t.Fatalf("%d %q", code, errs)
	}
}

// A refusal that the client side can cure carries the remedy.
func TestInsecureTransportSaysTheRemedy(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		problem(w, 403, "insecure_transport", "The data transfer and the live transfer need a connection over TLS.")
	})
	e := newEnv(t, f)
	code, _, errs := e.run("live-transfer", "list")
	if code != ExitForbidden || !strings.Contains(errs, "remedy: this operation needs HTTPS: use --url https://") {
		t.Fatalf("%d %q", code, errs)
	}
	_, _, js := e.run("--json", "live-transfer", "list")
	if strings.Contains(js, "remedy") {
		t.Fatalf("--json must stay the problem document alone: %q", js)
	}
}

// A missing path parameter of "api call" is a usage error (exit 2) that names the flag.
func TestApiCallMissingPathParameterIsUsage(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) { writeJSONBody(w, 200, `{}`) })
	e := newEnv(t, f)
	code, _, errs := e.run("api", "call", "getDatabase")
	if code != ExitUsage || !strings.Contains(errs, "--path databaseName=VALUE") {
		t.Fatalf("%d %q", code, errs)
	}
}
