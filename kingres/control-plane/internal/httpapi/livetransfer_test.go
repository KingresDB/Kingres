// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

func liveOps() []contract.Operation {
	var out []contract.Operation
	for _, op := range contract.Operations() {
		if op.Tag == tagLiveTransfer {
			out = append(out, op)
		}
	}
	return out
}

// The guards of every operation of the live transfer, in their order: no credential is 401; a role below the role of the operation is 403
// forbidden; a request that did not arrive over TLS is 403 insecure_transport (the body of some of them carries a password); the
// switch off is 403 live_transfer_disabled (rule R1); and with the switch on no guard refuses.
func TestLiveTransferGuards(t *testing.T) {
	ops := liveOps()
	if len(ops) != 12 {
		t.Fatalf("%d operations have the tag %q, want 12", len(ops), tagLiveTransfer)
	}
	e := newEnv(t)
	e.initialize()
	tok := map[string]string{}
	for _, r := range auth.ClusterRoles {
		tok[r] = e.token(r)
	}
	for _, op := range ops {
		path := concretePath(op.Path)
		do := func(role string, tls bool) (int, string) {
			w := e.do(req{method: op.Method, path: path, bearer: tok[role], body: bodyFor0(op.Method), tls: tls})
			return w.Code, w.Body.String()
		}
		is := func(status int, body, code string) bool {
			return status == 403 && strings.Contains(body, `"code":"`+code+`"`)
		}
		setTransfer(e, false)
		if st, _ := do("", true); st != 401 {
			t.Errorf("%s anonymous: %d", op.ID, st)
		}
		for _, r := range auth.ClusterRoles {
			if auth.Allows([]string{r}, op.Role) {
				continue
			}
			if st, b := do(r, true); !is(st, b, "forbidden") {
				t.Errorf("%s as %s: %d %s", op.ID, r, st, b)
			}
		}
		if st, b := do(auth.RoleAdmin, false); !is(st, b, "insecure_transport") {
			t.Errorf("%s over plain HTTP: %d %s", op.ID, st, b)
		}
		if st, b := do(auth.RoleAdmin, true); !is(st, b, "live_transfer_disabled") {
			t.Errorf("%s with the switch off: %d %s", op.ID, st, b)
		}
		setTransfer(e, true)
		if st, b := do(auth.RoleAdmin, true); is(st, b, "live_transfer_disabled") || is(st, b, "insecure_transport") || is(st, b, "forbidden") || st == 401 {
			t.Errorf("%s with the switch on is refused by a guard: %d %s", op.ID, st, b)
		}
	}
}

// A switch that cannot be read refuses and never lets an operation through.
func TestLiveTransferSwitchUnreadableFailsClosed(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	e.mem.Settings.LiveTransfer = nil // a store that knows no setting counts as off
	w := e.do(req{method: "GET", path: "/api/v1/transfer-connections", bearer: admin, tls: true})
	if w.Code != 403 || !strings.Contains(w.Body.String(), "live_transfer_disabled") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

// The record shows no secret, whatever the service puts in it, and the request is strict: a member that the schema does not have, such as
// a name on an update, is refused by name and not silently dropped.
func TestTheConnectionShowsNoSecretAndTheBodyIsStrict(t *testing.T) {
	at, code, v := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), "ok", 180003
	c := connectionOf(transferconn.Connection{ID: 3, Name: "t1", Purpose: "target", Host: "db.example.org", Port: 5432, Database: "app", User: "u", SSLMode: "verify-full",
		HasPassword: true, RootCertificateDigest: strings.Repeat("a", 64), CreatedBy: "alice", CreatedAt: at, LastTestAt: &at, LastTestCode: &code, LastTestVersion: &v})
	b, _ := json.Marshal(c)
	for _, bad := range []string{"password", "clientKey", "secret", "rootCertificate\""} {
		if strings.Contains(string(b), bad) {
			t.Errorf("the record carries %q: %s", bad, b)
		}
	}
	if !strings.Contains(string(b), `"hasPassword":true`) || !strings.Contains(string(b), `"lastTest":{"at"`) || !strings.Contains(string(b), `"rootCertificateDigest":"aaaa`) {
		t.Errorf("%s", b)
	}
	s := &Server{deps: Deps{MaxBodyBytes: 1 << 20}}
	for body, ok := range map[string]bool{
		`{"host":"db.example.org"}`:   true,
		`{"name":"renamed"}`:          false,
		`{"purpose":"source"}`:        false,
		`{"password":"pw","extra":1}`: false,
		`[1]`:                         false,
		`{"port":"5432"}`:             false,
		``:                            false,
	} {
		r := httptest.NewRequest(http.MethodPut, "/x", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		var v api.TransferConnectionUpdate
		err := s.decodeStrict(httptest.NewRecorder(), r, &v)
		if (err == nil) != ok {
			t.Errorf("%q: %v", body, err)
		}
		if err != nil && strings.Contains(err.Error(), "pw") {
			t.Errorf("the error carries the body: %v", err)
		}
	}
}

// Every operation of the tag is run by the manager leader: the records and the sealed logins are its, and the test of a connection is
// made from the leader only (no server but the leader connects to another server, rule R3).
func TestEveryLiveTransferOperationGoesToTheLeader(t *testing.T) {
	for _, op := range liveOps() {
		if !forwardsToLeader(op) {
			t.Errorf("%s is not forwarded to the leader", op.ID)
		}
	}
}

// The service of the connections is built with the check of a changed login: without it a wrong new password would replace a working one. The check refuses what the
// guard refuses (a loopback address needs no connection to be refused) and says nothing of the other server.
func TestTheConnectionsAreBuiltWithTheCheckOfAChangedLogin(t *testing.T) {
	svc := connectionService(livetransfer.Records{Run: func(context.Context, func(tx pgx.Tx) error) error { return nil }}, transferconn.NoStore{}, func(context.Context) ([]netip.Addr, error) { return nil, nil })
	if svc.Pending.Records.Run == nil {
		t.Fatal("a write of a login is not put on the list of secrets that no row names yet")
	}
	if svc.Check == nil {
		t.Fatal("a changed login is not tried before it replaces the old one")
	}
	err := svc.Check(context.Background(), transferconn.Connection{Purpose: transferconn.PurposeTarget, Host: "127.0.0.1", Port: 5432, Database: "app", User: "u", SSLMode: transferconn.SSLVerifyFull},
		transferconn.Secrets{transferconn.SecretPassword: []byte("secret-pass-1")})
	if !errors.Is(err, transferconn.ErrCheckFailed) || strings.Contains(err.Error(), "secret-pass") {
		t.Errorf("%v", err)
	}
}
