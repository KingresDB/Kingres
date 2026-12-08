// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
)

// POST /clone/step (phase 23, design section 18): a closed call of the table, leader only and handled by the backend; a kind that changes a database is accepted only with
// the fence header of a task run, and a read is not.
func TestCloneStepIsFencedPerKind(t *testing.T) {
	if p, ok := Calls[clonesnap.CallCloneStep]; !ok || p != LeaderOnly {
		t.Fatalf("POST /clone/step must be in the table with the policy LeaderOnly: %v %v", p, ok)
	}
	if !handled[clonesnap.CallCloneStep] {
		t.Fatal("POST /clone/step must be dispatched to the backend")
	}
	e := newEnv(t)
	leaderC := cert(t, e.ca, "leader")
	peerC := cert(t, e.ca, "server2")
	lc, pc := e.client(&leaderC), e.client(&peerC)
	post := func(c *http.Client, body, token string) (int, string) {
		req, _ := http.NewRequest("POST", e.srv.URL+Prefix+"/clone/step", bytes.NewBufferString(body))
		req.Header.Set(HeaderVersion, Version)
		if token != "" {
			req.Header.Set(fence.Header, token)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct{ Error string }
		_ = jsonDecode(resp, &out)
		return resp.StatusCode, out.Error
	}
	// The decision is per kind and written out here, so that a kind that is made read only by mistake fails this test and not only the loop below (which asks the same function).
	wantReadOnly := map[string]bool{"inspect": true, "stamps": true, "list-private": true, "catalog": true, "door": false, "quiet": false, "end": false, "open": false, "copy": false, "cancelcopy": false, "drop-private": false, "rename": false, "props": false, "swap": false, "endstandby": false, "empty": false}
	if len(wantReadOnly) != len(clonesnap.StepKinds) {
		t.Fatalf("the table names %d kinds and the call has %d: a new kind needs a decision here", len(wantReadOnly), len(clonesnap.StepKinds))
	}
	for _, kind := range clonesnap.StepKinds {
		if ro, ok := wantReadOnly[kind]; !ok || ro != clonesnap.ReadOnlyStep(kind) {
			t.Errorf("kind %s: read only is %v, the table says %v", kind, clonesnap.ReadOnlyStep(kind), ro)
		}
	}
	for _, kind := range clonesnap.StepKinds {
		body := `{"kind":"` + kind + `","instance":1,"database":"shop","params":{}}`
		st, code := post(lc, body, "")
		if clonesnap.ReadOnlyStep(kind) {
			// The test backend has no handler, so a call that passes the fence check ends at "not available".
			if st != 501 || code != "not_available" {
				t.Errorf("%s without a fence: %d %q (a read needs none)", kind, st, code)
			}
		} else if st != 400 || code != "bad_request" {
			t.Errorf("%s without a fence: %d %q (must be refused)", kind, st, code)
		}
		if st, code := post(lc, body, "9:2"); st != 501 || code != "not_available" {
			t.Errorf("%s with a fence: %d %q", kind, st, code)
		}
	}
	// A kind that does not exist and a body that is not JSON are not read only.
	if st, _ := post(lc, `{"kind":"drop-everything"}`, ""); st != 400 {
		t.Errorf("an unknown kind: %d", st)
	}
	if st, _ := post(lc, `not json`, ""); st != 400 {
		t.Errorf("a body that is not JSON: %d", st)
	}
	// A superseded run is refused for a kind that changes something.
	if st, _ := post(lc, `{"kind":"door","instance":1,"database":"shop","params":{}}`, "11:5"); st != 501 {
		t.Fatalf("epoch 5: %d", st)
	}
	if st, code := post(lc, `{"kind":"door","instance":1,"database":"shop","params":{}}`, "11:4"); st != 409 || code != "fenced" {
		t.Errorf("a superseded run: %d %q", st, code)
	}
	// A server that is not the leader is refused before anything else.
	if st, code := post(pc, `{"kind":"inspect","instance":1,"database":"shop","params":{}}`, ""); st != 403 || code != "not_leader" {
		t.Errorf("a peer: %d %q", st, code)
	}
}

// The sweep of the private clone databases (design of phase 23, section 31) sends drop-private under the reserved task number of the sweep and the term of the scheduler as
// the epoch: the receiver accepts the current leader's term and refuses the term of a leader that was overtaken. The number is the one that internal/ops builds the token with.
func TestSweepDropIsAcceptedWithTheCurrentTermAndRefusedWithAnOldOne(t *testing.T) {
	const sweepTask = int64(1) << 42 // ops.CloneSweepFenceTask (the ops package cannot be imported here)
	e := newEnv(t)
	lc := cert(t, e.ca, "leader")
	c := e.client(&lc)
	drop := func(tok string) int {
		req, _ := http.NewRequest("POST", e.srv.URL+Prefix+"/clone/step", bytes.NewBufferString(`{"kind":"drop-private","instance":1,"database":"kingres_clone_7_0123456789ab","params":{}}`))
		req.Header.Set(HeaderVersion, Version)
		if tok != "" {
			req.Header.Set(fence.Header, tok)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if st := drop(""); st != 400 {
		t.Fatalf("a drop without a token: %d, want 400", st)
	}
	// the test backend has no handler, so a call that passes the fence ends at 501
	if st := drop(fence.Token{Task: sweepTask, Epoch: 9}.String()); st != 501 {
		t.Fatalf("a sweep drop of term 9: %d, want 501 (accepted by the fence)", st)
	}
	if st := drop(fence.Token{Task: sweepTask, Epoch: 8}.String()); st != 409 {
		t.Fatalf("a sweep drop of term 8 after 9: %d, want 409", st)
	}
	if st := drop(fence.Token{Task: sweepTask, Epoch: 10}.String()); st != 501 {
		t.Fatalf("a sweep drop of term 10: %d, want 501", st)
	}
}
