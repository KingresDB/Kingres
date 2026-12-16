// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The state of a failure (a KE code of the extension steps, a SQLSTATE of PostgreSQL) travels between servers in its own field; the sentence of the call error does not repeat it. The detail of a problem and the message of a task keep it at the end ("(SQLSTATE KE001)"), as the contract says. A server of 0.5.0 sent it at the end of the sentence as "(SQLSTATE xxxxx)" and is still understood.

func TestSplitSQLStateTakesTheStateOffTheEndOfASentence(t *testing.T) {
	for _, c := range []struct{ in, text, state string }{
		{"Version 9.9 of pgcrypto is not tested for PostgreSQL 18. (SQLSTATE KE001)", "Version 9.9 of pgcrypto is not tested for PostgreSQL 18.", "KE001"},
		{"ERROR: could not obtain lock (SQLSTATE 55P03)", "ERROR: could not obtain lock", "55P03"},
		{"no state here", "no state here", ""},
		{"SQLSTATE 42704: role does not exist", "SQLSTATE 42704: role does not exist", ""}, // the leading form is not a suffix
		{"a (SQLSTATE KE001) in the middle of text", "a (SQLSTATE KE001) in the middle of text", ""},
		{"quoted data (SQLSTATE nope)", "quoted data (SQLSTATE nope)", ""},
	} {
		text, state := SplitSQLState(c.in)
		if text != c.text || state != c.state {
			t.Errorf("%q: text %q state %q, want %q %q", c.in, text, state, c.text, c.state)
		}
	}
}

func TestAnExtensionErrorKeepsItsStateInTheFieldAndAtTheEndOfTheText(t *testing.T) {
	e := extErr(problem.ExtensionNotListed, "the extension %s is not in the registry (SQLSTATE KE001)", "x")
	if e.msg != "the extension x is not in the registry" || e.state != "KE001" || e.Error() != e.msg+" (SQLSTATE KE001)" {
		t.Fatalf("%+v", e)
	}
	if ce := e.callError(); ce.SQLState != "KE001" || strings.Contains(ce.Message, "SQLSTATE") {
		t.Errorf("the call error: %+v", ce)
	}
	// clients of the API match the KE code in the detail of a refusal (the contract says so), so the sentence that a person reads keeps it
	if p := asProblem(e); !strings.Contains(p.Error(), "(SQLSTATE KE001)") {
		t.Errorf("the problem of a request: %v", p)
	}
}

func TestAnExtensionErrorFromAnotherServerIsReadFromTheFieldThenFromTheText(t *testing.T) {
	code := string(problem.ServerRequirementMissing)
	// a server of 0.5.1 sends the field
	got := asExtError("b", &peerclient.APIError{Status: 409, Code: code, Message: "the package lacks x", SQLState: "KE004"}).(*extError)
	if got.state != "KE004" || got.msg != "server b: the package lacks x" || got.code != problem.ServerRequirementMissing {
		t.Errorf("field: %+v", got)
	}
	// a server of 0.5.0 sends the state in the text
	got = asExtError("c", &peerclient.APIError{Status: 409, Code: code, Message: "the package lacks x (SQLSTATE KE004)"}).(*extError)
	if got.state != "KE004" || got.msg != "server c: the package lacks x" {
		t.Errorf("text: %+v", got)
	}
	// the field wins, and a field that is not a state is not believed
	got = asExtError("d", &peerclient.APIError{Status: 409, Code: code, Message: "m (SQLSTATE KE004)", SQLState: "KE003"}).(*extError)
	if got.state != "KE003" {
		t.Errorf("the field wins: %+v", got)
	}
	got = asExtError("e", &peerclient.APIError{Status: 409, Code: code, Message: "m", SQLState: "not a state"}).(*extError)
	if got.state != "" {
		t.Errorf("a field that is not a state: %+v", got)
	}
}

func TestHealableReadsTheStateFieldFirst(t *testing.T) {
	mk := func(msg, state string) error {
		return &peerclient.APIError{Status: 422, Code: "apply_failed", Message: msg, SQLState: state}
	}
	if healable(mk("ERROR: syntax error", "42601")) {
		t.Error("a state of the field that waiting does not change is final")
	}
	if !healable(mk("ERROR: could not obtain lock", "55P03")) {
		t.Error("a lock heals")
	}
	// the field wins over the text, and a peer of 0.5.0 (no field) is read from the text as before
	if !healable(mk("ERROR: x (SQLSTATE 42601)", "55P03")) {
		t.Error("the field wins")
	}
	if healable(mk("ERROR: syntax error (SQLSTATE 42601)", "")) {
		t.Error("the text is the fallback")
	}
	if SQLStateOf("SQLSTATE 42704: role x does not exist") != "42704" || SQLStateOf("ERROR: x (SQLSTATE 55P03)") != "55P03" || SQLStateOf("plain") != "" {
		t.Error("SQLStateOf")
	}
	_ = errors.New
}
