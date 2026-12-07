// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The trust file download with the witness policy (contract 0.51.0, choice I-1 of the design, section 26).
func TestTrustFileDownloadWithTheWitnessPolicy(t *testing.T) {
	signer, wit := &fakeSigner{}, &fakeWitnesses{}
	e := newEnv(t, func(d *Deps) { d.LedgerSigning, d.LedgerWitnesses = signer, wit })
	e.initialize()
	chk := newSchemaChecker(t)
	ro := e.token(auth.RoleReadonly)
	const path = "/api/v1/ledger/signing/trust-file"

	plain := e.do(req{method: "GET", path: path, bearer: ro})
	if plain.Code != 200 || strings.Contains(plain.Body.String(), "witness_policy") {
		t.Fatalf("without the parameter: %d %s", plain.Code, plain.Body.String())
	}
	off := e.do(req{method: "GET", path: path + "?witnessPolicy=false", bearer: ro})
	if off.Code != 200 || off.Body.String() != plain.Body.String() {
		t.Fatalf("witnessPolicy=false must give the plain file: %d %s", off.Code, off.Body.String())
	}

	w := e.do(req{method: "GET", path: path + "?witnessPolicy=true", bearer: ro})
	if w.Code != 200 {
		t.Fatalf("with the policy: %d %s", w.Code, w.Body.String())
	}
	if err := chk.validateResponse("getLedgerTrustFile", "200", w.Body.Bytes()); err != nil {
		t.Errorf("does not match the contract: %v\n%s", err, w.Body.String())
	}
	if cd := w.Header().Get("Content-Disposition"); cd != `attachment; filename="trust.json"` || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", w.Header())
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var pol map[string]any
	if err := json.Unmarshal(got["witness_policy"], &pol); err != nil || pol["threshold"] != float64(2) {
		t.Errorf("the member: %s %v", got["witness_policy"], err)
	}
	// Every member of the plain file is still there, byte for byte in its place: the policy comes after the last member.
	var base map[string]json.RawMessage
	if err := json.Unmarshal(plain.Body.Bytes(), &base); err != nil {
		t.Fatal(err)
	}
	for k, v := range base {
		if string(got[k]) != string(v) {
			t.Errorf("member %s changed: %s vs %s", k, got[k], v)
		}
	}
	if !strings.HasPrefix(w.Body.String(), strings.TrimSuffix(strings.TrimRight(plain.Body.String(), "\n"), "\n}")) || !strings.HasSuffix(w.Body.String(), "}\n") {
		t.Errorf("the text of the plain file is not kept:\n%s", w.Body.String())
	}

	wantProblem(t, e.do(req{method: "GET", path: path + "?witnessPolicy=yes", bearer: ro}), 400, "validation_failed")

	// A policy that is not valid (threshold 0, a failed validation) is the answer of the policy operation, not a file without it.
	wit.fail = problem.New(problem.LedgerWitnessPolicyInvalid, "The threshold is 0: no witness policy is set.")
	wantProblem(t, e.do(req{method: "GET", path: path + "?witnessPolicy=true", bearer: ro}), 422, "ledger_witness_policy_invalid")

	// A server without the witnesses cannot add the policy; the plain download stays possible.
	e2 := newEnv(t, func(d *Deps) { d.LedgerSigning = signer })
	e2.initialize()
	wantProblem(t, e2.do(req{method: "GET", path: path + "?witnessPolicy=true", bearer: e2.token(auth.RoleReadonly)}), 422, "unsupported_operation")
	if w := e2.do(req{method: "GET", path: path, bearer: e2.token(auth.RoleReadonly)}); w.Code != 200 {
		t.Errorf("plain download: %d", w.Code)
	}
}

func TestWithWitnessPolicyRefusesWhatItCannotKeep(t *testing.T) {
	for name, in := range map[string]string{"not json": "nope", "an array": "[]", "has one already": `{"witness_policy": {}}`, "empty": ""} {
		if _, err := withWitnessPolicy([]byte(in), map[string]any{"threshold": 1}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The trust file download with the notary policy (choice I-8 of the design, section 26): its own parameter, off by default, the same bytes in front,
// both members together in a fixed order, and a refusal instead of a file without the member.
func TestTrustFileDownloadWithTheNotaryPolicy(t *testing.T) {
	signer, wit, not := &fakeSigner{}, &fakeWitnesses{}, &fakeNotary{}
	e := newEnv(t, func(d *Deps) { d.LedgerSigning, d.LedgerWitnesses, d.LedgerNotary = signer, wit, not })
	e.initialize()
	chk := newSchemaChecker(t)
	ro := e.token(auth.RoleReadonly)
	const path = "/api/v1/ledger/signing/trust-file"

	plain := e.do(req{method: "GET", path: path, bearer: ro})
	if plain.Code != 200 || strings.Contains(plain.Body.String(), "notary_policy") {
		t.Fatalf("without the parameter: %d %s", plain.Code, plain.Body.String())
	}
	if off := e.do(req{method: "GET", path: path + "?notaryPolicy=false", bearer: ro}); off.Code != 200 || off.Body.String() != plain.Body.String() {
		t.Fatalf("notaryPolicy=false must give the plain file: %d %s", off.Code, off.Body.String())
	}
	n := e.do(req{method: "GET", path: path + "?notaryPolicy=true", bearer: ro})
	if n.Code != 200 {
		t.Fatalf("with the notary policy: %d %s", n.Code, n.Body.String())
	}
	if err := chk.validateResponse("getLedgerTrustFile", "200", n.Body.Bytes()); err != nil {
		t.Errorf("does not match the contract: %v\n%s", err, n.Body.String())
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(n.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var pol map[string]any
	if err := json.Unmarshal(got["notary_policy"], &pol); err != nil || pol["chain_id"] != "kingres-notary" {
		t.Errorf("the member: %s %v", got["notary_policy"], err)
	}
	if _, has := got["witness_policy"]; has {
		t.Error("the witness policy must not come along unasked")
	}
	if !strings.HasPrefix(n.Body.String(), strings.TrimSuffix(strings.TrimRight(plain.Body.String(), "\n"), "\n}")) || !strings.HasSuffix(n.Body.String(), "}\n") {
		t.Errorf("the text of the plain file is not kept:\n%s", n.Body.String())
	}

	// Both parameters: the witness policy first, then the notary policy, after the members of the signer.
	b := e.do(req{method: "GET", path: path + "?witnessPolicy=true&notaryPolicy=true", bearer: ro})
	if b.Code != 200 {
		t.Fatalf("both: %d %s", b.Code, b.Body.String())
	}
	iw, in := strings.Index(b.Body.String(), `"witness_policy"`), strings.Index(b.Body.String(), `"notary_policy"`)
	if iw < 0 || in < iw {
		t.Errorf("order of the members (witness %d, notary %d):\n%s", iw, in, b.Body.String())
	}
	if err := chk.validateResponse("getLedgerTrustFile", "200", b.Body.Bytes()); err != nil {
		t.Errorf("both do not match the contract: %v", err)
	}

	wantProblem(t, e.do(req{method: "GET", path: path + "?notaryPolicy=yes", bearer: ro}), 400, "validation_failed")

	// No proof stored yet: the answer of the policy is the answer of the download, not a file without the member.
	not.fail = problem.New(problem.Conflict, "No registration proof of the notary is stored yet.")
	wantProblem(t, e.do(req{method: "GET", path: path + "?notaryPolicy=true", bearer: ro}), 409, "conflict")

	// A server without the notary cannot add the policy; the plain download stays possible.
	e2 := newEnv(t, func(d *Deps) { d.LedgerSigning = signer })
	e2.initialize()
	wantProblem(t, e2.do(req{method: "GET", path: path + "?notaryPolicy=true", bearer: e2.token(auth.RoleReadonly)}), 422, "unsupported_operation")
}

func TestWithMemberRefusesWhatItCannotKeep(t *testing.T) {
	if _, err := withMember([]byte(`{"notary_policy": {}}`), "notary_policy", map[string]any{"chain_id": "x"}); err == nil {
		t.Error("a file that has the member was accepted")
	}
	out, err := withMember([]byte("{\n  \"a\": 1\n}\n"), "notary_policy", map[string]any{"chain_id": "x"})
	if err != nil || !strings.HasPrefix(string(out), "{\n  \"a\": 1,\n  \"notary_policy\": {") {
		t.Errorf("%q %v", out, err)
	}
}
