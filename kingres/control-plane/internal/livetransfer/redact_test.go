// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"strings"
	"testing"
)

// No verb prints the password of the replication role, the verifier or a statement that carries them.
func TestNothingThatHoldsThePasswordPrintsIt(t *testing.T) {
	const pw = "Sup3r-secret-pw-0123456789"
	r, _, _, _, _ := newRun()
	r.Password = pw
	spec := SubscriptionSpec{Identity: testIdent, Group: 1, Endpoints: []Endpoint{{"10.0.0.1", 5432}}, Database: "app", Role: "kingres_xfer_7", Password: pw, RootCert: "system", Major: 18}
	create, err := CreateSubscription(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(create.SQL, pw) {
		t.Fatal("the statement does not carry the password: the test proves nothing")
	}
	role := RoleSpec{ID: 7, Database: "app", SCRAMVerifier: pw, ConnLimit: 2}
	things := map[string]any{"stmt": create, "stmt ptr": &create, "spec": spec, "spec ptr": &spec, "run": *r, "run ptr": r, "role": role, "stmts": []Stmt{create}, "map": map[string]Stmt{"a": create}}
	for name, v := range things {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
			if out := fmt.Sprintf(verb, v); strings.Contains(out, pw) {
				t.Errorf("%s with %s prints the password: %s", name, verb, out)
			}
		}
	}
	if err := fmt.Errorf("failed: %v", create); strings.Contains(err.Error(), pw) {
		t.Error("an error that wraps a statement prints the password")
	}
}
