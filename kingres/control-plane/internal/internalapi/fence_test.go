// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
)

// call makes GET /resources (a leader-only call) with the fence header (when not empty).
func (e *env) callFenced(c *http.Client, token string) (int, string) {
	req, _ := http.NewRequest("GET", e.srv.URL+Prefix+"/resources", nil)
	req.Header.Set(HeaderVersion, Version)
	if token != "" {
		req.Header.Set(fence.Header, token)
	}
	resp, err := c.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct{ Error string }
	_ = jsonDecode(resp, &out)
	return resp.StatusCode, out.Error
}

func TestSupersededRunIsRefused(t *testing.T) {
	e := newEnv(t)
	leaderC := cert(t, e.ca, "leader")
	peerC := cert(t, e.ca, "server2")
	lc, pc := e.client(&leaderC), e.client(&peerC)

	if st, _ := e.callFenced(lc, ""); st != 200 {
		t.Fatalf("a call without a fence must be unaffected: %d", st)
	}
	if st, _ := e.callFenced(lc, "9:2"); st != 200 {
		t.Fatalf("epoch 2: %d", st)
	}
	if st, _ := e.callFenced(lc, "9:2"); st != 200 {
		t.Fatalf("the same epoch again: %d", st)
	}
	if st, code := e.callFenced(lc, "9:1"); st != 409 || code != "fenced" {
		t.Fatalf("the late call of epoch 1 after epoch 2: %d %q", st, code)
	}
	if st, _ := e.callFenced(lc, "9:3"); st != 200 {
		t.Fatalf("a newer epoch: %d", st)
	}
	if st, code := e.callFenced(lc, "nonsense"); st != 400 || code != "bad_request" {
		t.Fatalf("a malformed token: %d %q", st, code)
	}
	if st, _ := e.callFenced(lc, ""); st != 200 {
		t.Fatalf("a call without a fence after fenced ones: %d", st)
	}
	// Only the leader's header counts: a peer cannot raise the epoch to block the leader,
	// its call is refused for what it is.
	if st, code := e.callFenced(pc, "9:99"); st != 403 || code != "not_leader" {
		t.Fatalf("a peer's fenced call: %d %q", st, code)
	}
	if st, _ := e.callFenced(lc, "9:3"); st != 200 {
		t.Fatalf("the leader's current epoch must still be accepted: %d", st)
	}
}

func jsonDecode(resp *http.Response, v any) error { return json.NewDecoder(resp.Body).Decode(v) }

// Phase 5 review L5: the freeze of a group is a call that only a live task run makes; it is refused without the fence header.
func TestTheFreezeCallNeedsTheFenceHeader(t *testing.T) {
	if !fenceRequired["POST /failover/freeze"] {
		t.Fatal("POST /failover/freeze must be in fenceRequired")
	}
	if fenceRequired["POST /failover/unfreeze"] {
		t.Fatal("the undo call stays unfenced")
	}
	for key := range fenceRequired {
		if _, ok := Calls[key]; !ok {
			t.Fatalf("%s has no policy", key)
		}
	}
}

// Phase 20: the calls of the WAL move that change files need the fence header; the one that only reads (POST /wal/state: the reads of the console and of
// the alerts, which are no task run) must not, or getWalDirectory answers nothing for any server but the leader's.
func TestTheWalMoveNeedsTheFenceHeaderAndTheWalStateDoesNot(t *testing.T) {
	for _, k := range []string{"POST /wal/prepare", "POST /wal/move"} {
		if !fenceRequired[k] {
			t.Errorf("%s must be in fenceRequired", k)
		}
	}
	if fenceRequired["POST /wal/state"] {
		t.Error("POST /wal/state is a read and must not need the fence header")
	}
	if Calls["POST /wal/state"] != LeaderOnly || !handled["POST /wal/state"] {
		t.Error("POST /wal/state is a leader-only call that the backend handles")
	}
}
