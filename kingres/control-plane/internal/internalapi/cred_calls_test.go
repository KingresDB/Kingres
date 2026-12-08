// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http/httptest"
	"path/filepath"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fwdproof"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
)

var credCallKeys = []string{"put", "promote", "discard", "delete", "forget", "wipe", "report", "rekey"}

// V-S1 of the design (credential-store-040.md 7.2) is settled by the policy of these calls: every call of the shared credential store is accepted from the
// current manager leader only. There is no call that reads a secret from a server (R-H5), so a follower has nothing to ask.
func TestCredCallsAreLeaderOnlyAndThereIsNoRead(t *testing.T) {
	for _, k := range credCallKeys {
		key := "POST /secrets/" + k
		if Calls[key] != LeaderOnly || !handled[key] {
			t.Errorf("%s must be a leader-only call that the backend handles", key)
		}
	}
	for key := range Calls {
		if strings.HasPrefix(key, "GET /secrets") || strings.Contains(key, "/secrets/get") || strings.Contains(key, "/secrets/fetch") || strings.Contains(key, "/secrets/export") || strings.Contains(key, "/secrets/read") {
			t.Errorf("%s: no call reads a secret from a server", key)
		}
	}
}

// T6, transport side: a member of the cluster that is not the leader, with a valid certificate, is refused by every call (403 not_leader) and nothing reaches the
// backend; the leader's call reaches it. A fence header that is superseded is refused for the leader too.
func TestCredCallsRefuseEveryMemberButTheLeader(t *testing.T) {
	e := newEnv(t)
	lc := cert(t, e.ca, "leader")
	pc := cert(t, e.ca, "server2")
	for _, k := range credCallKeys {
		path := "/secrets/" + k
		st, out, err := e.do(e.client(&pc), "POST", path, Version, map[string]any{"id": "s-1", "gen": 1})
		if err != nil || st != http.StatusForbidden || out["error"] != "not_leader" {
			t.Errorf("POST %s as a follower: %d %v %v", path, st, out, err)
		}
		st, out, err = e.do(e.client(&lc), "POST", path, Version, map[string]any{"id": "s-1", "gen": 1})
		if err != nil || st == http.StatusForbidden || st == http.StatusNotFound {
			t.Errorf("POST %s as the leader: %d %v %v", path, st, out, err)
		}
	}
	// a body that carries a value is not echoed in a refusal
	_, out, _ := e.do(e.client(&pc), "POST", "/secrets/put", Version, map[string]any{"id": "s-1", "fields": map[string]any{"password": "CANARY-in-the-body"}})
	for _, v := range out {
		if s, ok := v.(string); ok && strings.Contains(s, "CANARY") {
			t.Fatalf("the refusal repeats the body: %v", out)
		}
	}
	// the fence of a run, when the call carries one, is a live run
	call := func(c *http.Client, tok string) int {
		req, _ := http.NewRequest("POST", e.srv.URL+Prefix+"/secrets/promote", strings.NewReader(`{"id":"s-1","gen":1}`))
		req.Header.Set(HeaderVersion, Version)
		req.Header.Set("Content-Type", "application/json")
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
	lcl := e.client(&lc)
	if st := call(lcl, "21:5"); st == http.StatusForbidden || st == http.StatusConflict {
		t.Fatalf("epoch 5: %d", st)
	}
	if st := call(lcl, "21:4"); st != http.StatusConflict {
		t.Fatalf("a superseded run: %d, want 409", st)
	}
	// M1 of the review: every write carries a fence (the task run, or the term of the reconcile loop); without one it is refused, and a read (report) needs none
	if st := call(lcl, ""); st != http.StatusBadRequest {
		t.Fatalf("a write without a fence: %d, want 400", st)
	}
	for _, k := range []string{"put", "promote", "discard", "delete", "forget", "wipe", "rekey"} {
		if !fenceRequired["POST /secrets/"+k] {
			t.Errorf("POST /secrets/%s must need the fence header", k)
		}
	}
	if fenceRequired["POST /secrets/report"] {
		t.Error("the report is a read")
	}
}

// R-M3 of the design (7.1): no log line of the internal API carries the body of a call. A secret travels in the body of /secrets/put (from the leader) and in the
// body of a forwarded request (from a follower to the leader); the logs that these two calls write, served and refused, hold the canary nowhere.
func TestNoBodyReachesTheLogs(t *testing.T) {
	ca, _ := pki.CreateCA(filepath.Join(t.TempDir(), "pki"), "t", time.Now())
	var logs bytes.Buffer
	be := Backend{
		Leader: func() string { return "leader" }, Self: "leader",
		State: func(context.Context) State {
			return State{ServerID: "leader", NodeState: "clustered", InternalVersion: Version}
		},
		Fence:  fence.NewRegistry(),
		Member: func(context.Context, string) (bool, error) { return true, nil },
		Handle: func(context.Context, string, string, []byte) (any, error) {
			return nil, &CallError{Status: http.StatusUnprocessableEntity, Code: "secret_refused", Message: "refused"}
		},
		Forward: func(_ context.Context, _ string, r ForwardRequest) (ForwardResponse, error) {
			return ForwardResponse{Status: 422, Body: []byte(`{"code":"refused"}`)}, nil
		},
		VerifyIdentity: func(context.Context, fwdproof.Kind, string, ForwardRequest) error { return nil },
	}
	s := New(ca, be, newLogger(&logs), nil)
	srv := httptest.NewUnstartedServer(s)
	srv.TLS = TLSConfig(cert(t, ca, "leader"))
	srv.StartTLS()
	defer srv.Close()
	const canary = "CANARY-xk39-body"
	mk := func(name string) *http.Client {
		c := cert(t, ca, name)
		tc := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: ca.Pool(), ServerName: "leader", Certificates: []tls.Certificate{c}}
		return &http.Client{Transport: &http.Transport{TLSClientConfig: tc}, Timeout: 10 * time.Second}
	}
	post := func(c *http.Client, path, body string) {
		req, _ := http.NewRequest("POST", srv.URL+Prefix+path, strings.NewReader(body))
		req.Header.Set(HeaderVersion, Version)
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	put := `{"id":"s-1","kind":"backup.s3","slot":"staged","gen":1,"binding":"x","token":"t","fields":{"secretAccessKey":"` + canary + `"}}`
	post(mk("leader"), "/secrets/put", put)  // served by the backend, which refuses
	post(mk("server2"), "/secrets/put", put) // refused at the door: not the leader
	post(mk("server2"), "/forward", `{"operationId":"setBackupRepositoryCredentials","identity":{"username":"alice","clusterRoles":["kingres_admin"]},"body":"`+canary+`"}`)
	if strings.Contains(logs.String(), canary) {
		t.Fatalf("a log line carries a body:\n%s", logs.String())
	}
	if logs.Len() == 0 {
		t.Log("the calls wrote no log line at all")
	}
}

// H-A of the second review: a call that is not a step of a task (the REST discard, the reconcile loop) carries the synthetic fence of the store under the term of its
// leader, and a real receiver accepts it, while the term of a leader that was overtaken is refused.
func TestTheSyntheticFencesOfTheStoreAreAcceptedAndAnOlderTermIsNot(t *testing.T) {
	e := newEnv(t)
	lc := cert(t, e.ca, "leader")
	c := e.client(&lc)
	call := func(path string, tok fence.Token) int {
		req, _ := http.NewRequest("POST", e.srv.URL+Prefix+path, strings.NewReader(`{"id":"s-1","gen":1}`))
		req.Header.Set(HeaderVersion, Version)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(fence.Header, tok.String())
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	op := credsvc.OpFenceTask
	if st := call("/secrets/discard", fence.Token{Task: op, Epoch: 7}); st == http.StatusBadRequest || st == http.StatusForbidden || st == http.StatusConflict {
		t.Fatalf("a discard from a REST request under term 7 was refused: %d", st)
	}
	if st := call("/secrets/discard", fence.Token{Task: op, Epoch: 6}); st != http.StatusConflict {
		t.Fatalf("a leader of term 6 after term 7: %d, want 409", st)
	}
	// the reconcile loop has its own number: its term does not block a discard of the same leader and the other way round
	if st := call("/secrets/put", fence.Token{Task: credsvc.ReconcileFenceTask, Epoch: 7}); st == http.StatusBadRequest || st == http.StatusConflict {
		t.Fatalf("the reconcile loop under term 7: %d", st)
	}
	if st := call("/secrets/promote", fence.Token{Task: credsvc.ReconcileFenceTask, Epoch: 5}); st != http.StatusConflict {
		t.Fatalf("a reconcile pass of an older term: %d", st)
	}
}
