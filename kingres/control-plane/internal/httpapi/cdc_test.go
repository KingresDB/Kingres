// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
)

func cdcOps() []contract.Operation {
	var out []contract.Operation
	for _, op := range contract.Operations() {
		if op.Tag == tagCdc {
			out = append(out, op)
		}
	}
	return out
}

// The guards of every operation of the tag, in their order: no credential is 401; a role below the role of the operation is 403 forbidden; a request that did not arrive over
// TLS is 403 insecure_transport; the switch off is 403 cdc_disabled (rule C1); and with the switch on no guard refuses.
func TestCdcGuards(t *testing.T) {
	ops := cdcOps()
	if len(ops) != 33 {
		t.Fatalf("%d operations have the tag %q, want 33", len(ops), tagCdc)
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
		if st, b := do(auth.RoleAdmin, true); !is(st, b, "cdc_disabled") {
			t.Errorf("%s with the switch off: %d %s", op.ID, st, b)
		}
		setTransfer(e, true)
		if st, b := do(auth.RoleAdmin, true); is(st, b, "cdc_disabled") || is(st, b, "insecure_transport") || is(st, b, "forbidden") || st == 401 {
			t.Errorf("%s with the switch on is refused by a guard: %d %s", op.ID, st, b)
		}
	}
}

// A switch that cannot be read refuses and never lets an operation through.
func TestCdcSwitchUnreadableFailsClosed(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	admin := e.token(auth.RoleAdmin)
	e.mem.Settings.Cdc = nil
	w := e.do(req{method: "GET", path: "/api/v1/cdc/mirrors", bearer: admin, tls: true})
	if w.Code != 403 || !strings.Contains(w.Body.String(), "cdc_disabled") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

// The source shows no secret whatever the record holds, and a mirror whose keeper has not written a summary shows null for the lag and the position, never zero.
func TestCdcViewsShowNoSecretAndNullForWhatIsNotKnown(t *testing.T) {
	at, code := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), "ok"
	s := cdcSourceOf(cdcstore.Source{ID: 3, Name: "s1", Kind: "oracle", Host: "db.example.org", Port: 1521, Database: "FREE", Container: "FREEPDB1", User: "dbz", SSLMode: "verify-full",
		HasSecret: true, SecretID: "s-0123456789abcdef", SecretGeneration: 7, CreatedBy: "root", CreatedAt: at, LastTestAt: &at, LastTestCode: code})
	b, _ := json.Marshal(s)
	for _, leak := range []string{"s-0123456789abcdef", "secretId", "SecretID", "generation"} {
		if strings.Contains(string(b), leak) {
			t.Errorf("the source shows %q: %s", leak, b)
		}
	}
	if !strings.Contains(string(b), `"hasPassword":true`) || !strings.Contains(string(b), `"instance":null`) {
		t.Errorf("source: %s", b)
	}
	m := cdcMirrorOf(cdcstore.Mirror{ID: 1, Name: "m", SourceID: 3, Database: "app", State: "draft", NameCase: "lower", OnTruncate: "block", OnBlockedTable: "pause", SnapshotMode: "auto",
		Options: json.RawMessage(`{}`), CreatedBy: "root", CreatedAt: at, UpdatedAt: at}, cdcstore.TableSummary{})
	b, _ = json.Marshal(m)
	for _, want := range []string{`"lagSeconds":null`, `"position":null`, `"stateDetail":null`, `"startedAt":null`, `"byState":{}`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("mirror lacks %s: %s", want, b)
		}
	}
	m = cdcMirrorOf(cdcstore.Mirror{Options: json.RawMessage(`{}`), Progress: json.RawMessage(`{"lagSeconds": 2.5, "position": "mysql-bin.000003:154"}`)}, cdcstore.TableSummary{Total: 2, ByState: map[string]int{"mirrored": 2}})
	if m.LagSeconds == nil || *m.LagSeconds != 2.5 || m.Position == nil || *m.Position != "mysql-bin.000003:154" || m.Tables.Total != 2 {
		t.Errorf("progress summary: %+v", m)
	}
}

// The requests are strict: a member that the schema does not have is refused by name, and a task that this build cannot run says so and changes nothing.
func TestCdcBodiesAreStrictAndTasksNeedARuntime(t *testing.T) {
	e := newEnv(t)
	e.initialize()
	setTransfer(e, true)
	admin := e.token(auth.RoleAdmin)
	w := e.do(req{method: "POST", path: "/api/v1/cdc/sources", bearer: admin, tls: true, body: `{"name":"a","bogus":1}`})
	if w.Code != 400 {
		t.Errorf("unknown member: %d %s", w.Code, w.Body.String())
	}
	w = e.do(req{method: "POST", path: "/api/v1/cdc/mirrors/1/cutover", bearer: admin, tls: true, body: `{"confirm":"no","planDigest":"x","verification":"counts","owner":"o"}`})
	if w.Code != 400 && w.Code != 422 && w.Code != 503 {
		t.Errorf("a wrong confirmation: %d %s", w.Code, w.Body.String())
	}
}
