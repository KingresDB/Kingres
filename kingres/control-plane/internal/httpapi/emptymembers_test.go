// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

func problemFields(t *testing.T, op, body string) []string {
	t.Helper()
	r := httptest.NewRequest("POST", "/x", nil)
	r = r.WithContext(context.WithValue(r.Context(), keyState, &reqState{operation: op}))
	p := checkEmptyMembers(r, []byte(body))
	if p == nil {
		return nil
	}
	var out []string
	for _, e := range p.Errors {
		out = append(out, e.Field)
	}
	return out
}

// A member that the contract does not allow empty is refused when it is present and empty, and is not read as "left out".
func TestAnEmptyMemberTheContractDoesNotAllowIsRefused(t *testing.T) {
	for _, c := range []struct{ op, body, want string }{
		{"distributeTable", `{"mode":""}`, "/mode"},
		{"exportTable", `{"delimiter":"","encoding":""}`, "/delimiter,/encoding"},
		{"importTable", `{"compression":""}`, "/compression"},
		{"createCdcMirror", `{"nameCase":"","onTruncate":""}`, "/nameCase,/onTruncate"},
		{"createInclusionProof", `{"op":""}`, "/op"},
		{"drainServer", `{"maxConcurrentMoves":0}`, "/maxConcurrentMoves"},
		{"installDatabaseExtension", `{"reason":""}`, "/reason"},
		{"createDatabase", `{"sharding":{"mode":""}}`, "/sharding/mode"},
		{"distributeTable", `{"mode":null}`, "/mode"},
		{"drainServer", `{"maxConcurrentMoves":null}`, "/maxConcurrentMoves"},
		{"createDatabase", `{"sharding":null}`, ""},
		{"distributeTable", `{"mode":"online"}`, ""},
		{"distributeTable", `{}`, ""},
		{"drainServer", `{"maxConcurrentMoves":2}`, ""},
		{"drainServer", `{}`, ""},
		{"listServers", `{"mode":""}`, ""},
	} {
		got := strings.Join(problemFields(t, c.op, c.body), ",")
		if got != c.want {
			t.Errorf("%s %s: refused %q, want %q", c.op, c.body, got, c.want)
		}
	}
}

// encoding/json reads a member whatever the case of its key, so the check of an empty member does too, and a key that differs from the name of the contract in case is refused
// on its own.
func TestAnEmptyMemberIsFoundWhateverTheCaseOfItsKey(t *testing.T) {
	for _, c := range []struct{ op, body, want string }{
		{"distributeTable", `{"MODE":""}`, "/MODE,/mode"},
		{"distributeTable", `{"Mode":"online"}`, "/Mode"},
		{"drainServer", `{"MaxConcurrentMoves":0}`, "/MaxConcurrentMoves,/maxConcurrentMoves"},
		{"createDatabase", `{"Sharding":{"MODE":""}}`, "/Sharding,/Sharding/MODE,/sharding/mode"},
		{"distributeTable", `{"mode":"online"}`, ""},
		{"distributeTable", `{"unknownThing":1}`, ""},
	} {
		got := strings.Join(problemFields(t, c.op, c.body), ",")
		if got != c.want {
			t.Errorf("%s %s: refused %q, want %q", c.op, c.body, got, c.want)
		}
	}
}
