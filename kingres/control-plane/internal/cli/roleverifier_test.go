// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoleVerifierFromFile(t *testing.T) {
	const vf = "SCRAM-SHA-256$4096:c2FsdHNhbHRzYWx0:c3RvcmVk:c2VydmVy"
	f := newFake(t, nil)
	e := newEnv(t, f)
	p := filepath.Join(e.dir, "vf")
	if err := os.WriteFile(p, []byte(vf+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"role", "create", "app", "--password-verifier-file", p}, {"role", "update", "app", "--password-verifier-file", p}} {
		code, out, errs := e.run(args...)
		if code != 0 {
			t.Fatalf("%v: %d %s", args, code, errs)
		}
		b := jsonOf(t, f.last().Body)
		if b["passwordVerifier"] != vf {
			t.Fatalf("%v: verifier %v", args, b["passwordVerifier"])
		}
		if _, ok := b["password"]; ok {
			t.Fatalf("%v: a password was sent too", args)
		}
		if strings.Contains(out+errs, vf) {
			t.Fatal("the verifier is in the output")
		}
	}
	if f.last().Method != "PATCH" || f.last().Path != "/api/v1/roles/app" {
		t.Fatalf("role update calls %s %s", f.last().Method, f.last().Path)
	}
	// The environment password is not sent next to a verifier.
	e.vars["KINGRES_ROLE_PASSWORD"] = "fromenv"
	e.run("role", "create", "app2", "--password-verifier-file", p)
	if _, ok := jsonOf(t, f.last().Body)["password"]; ok {
		t.Fatal("the password of the environment was sent with a verifier")
	}
	// Both files together are a usage error.
	pw := filepath.Join(e.dir, "pw")
	os.WriteFile(pw, []byte("s3cret-secret\n"), 0o600)
	if code, _, _ := e.run("role", "create", "app3", "--password-file", pw, "--password-verifier-file", p); code != ExitUsage {
		t.Fatalf("both secrets: %d", code)
	}
}
