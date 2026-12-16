// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"testing"
)

// A detail view without columns of its own shows a nested object through its
// members and cuts nothing off ("cluster settings" showed {"enabled":true,...).
func TestDetailViewShowsNestedMembersWithoutCutting(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"name":"c","servers":{"live":3,"dead":0,"decommissioning":0,"draining":0,"pendingRebalance":0,"suspect":0,"unknown":0},"list":[{"a":"`+strings.Repeat("x", 90)+`"}]}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("cluster", "settings")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	for _, want := range []string{"servers.live", "servers.pendingRebalance", strings.Repeat("x", 90)} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "...") {
		t.Fatalf("cut off: %s", out)
	}
}

// "cluster status" showed the server counts as a JSON text cut at 70 characters.
func TestClusterStatusShowsTheServerCounts(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		writeJSONBody(w, 200, `{"name":"c","servers":{"dead":0,"decommissioning":0,"draining":1,"live":3,"pendingRebalance":0,"suspect":2,"unknown":0}}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("cluster", "status")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	if !strings.Contains(out, "live 3, draining 1, suspect 2") || strings.Contains(out, "{") {
		t.Fatalf("%s", out)
	}
}

// A value that merely ends in "..." is not a cut one and is shown as it is; a list of objects is shown in full up to a bound and says how much it left out.
func TestDetailViewTellsACutFromATextThatEndsInDots(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, body []byte) {
		items := strings.TrimSuffix(strings.Repeat(`{"a":"`+strings.Repeat("y", 40)+`"},`, 200), ",")
		writeJSONBody(w, 200, `{"name":"c","note":"waiting...","list":[`+items+`]}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("cluster", "settings")
	if code != 0 {
		t.Fatalf("exit %d %q", code, errs)
	}
	if !strings.Contains(out, "waiting...") || strings.Contains(out, `"waiting..."`) {
		t.Errorf("a text that ends in dots was treated as a cut list:\n%s", out)
	}
	if !strings.Contains(out, "more characters; --json prints all of it") {
		t.Errorf("a very long list is not bounded:\n%s", out)
	}
	if strings.Count(out, strings.Repeat("y", 40)) > detailLimit/40+1 {
		t.Errorf("more than the bound was printed")
	}
}
