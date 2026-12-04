// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The guard of the hold-out: while the stored bind password is held out of the release, ldapbindpasswd appears in no rendered pg_hba line, whatever the rules
// and the resolver hold. A rule that names a reference becomes a reject line.
func TestRendererNeverWritesTheBindPasswordWhileHeldOut(t *testing.T) {
	restore := secretstore.SetStoredPasswordAvailable(false)
	defer restore()
	rules := []HBARule{searchBind("dirpw"), rule("hostssl", "scram-sha-256", nil)}
	good := func(string) (string, string, error) { return canon(t, "dirpw"), "pa55 word#", nil }
	for name, res := range map[string]SecretResolver{"a resolver with the password": good, "no resolver": nil} {
		text, err := RenderHBAForBuildSecrets(rules, true, NodeTrust{}, nil, res)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(strings.ToLower(text), "ldapbindpasswd") || strings.Contains(text, "pa55") {
			t.Errorf("%s: the password is written:\n%s", name, text)
		}
	}
	text, err := RenderHBAForBuildSecrets(rules, true, NodeTrust{}, nil, good)
	if err != nil || !strings.Contains(text, "reject # "+RejectSecretMarker) {
		t.Fatalf("a rule that names a reference must be written as reject: %v\n%s", err, text)
	}
	// a rule that carries the option by another way (a search filter that holds the word) cannot slip it through either
	o := &HBAOptions{Servers: []string{"h"}, BaseDN: "dc=x", SearchFilter: "(uid=$username) ldapbindpasswd=x"}
	if out, err := RenderHBAForBuildSecrets([]HBARule{rule("hostssl", "ldap", o)}, true, NodeTrust{}, nil, nil); err == nil && strings.Contains(strings.ToLower(out), "ldapbindpasswd") {
		t.Fatalf("written:\n%s", out)
	}
}
