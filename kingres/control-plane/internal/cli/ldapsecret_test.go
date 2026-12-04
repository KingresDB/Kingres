// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func setArgs(extra ...string) []string {
	return append([]string{"ldap-secret", "set", "dir", "--servers", "ldap.example.org", "--bind-dn", "cn=svc,dc=example,dc=org", "--acknowledge-clear-password", "--yes"}, extra...)
}

// TestConsoleAndCliHandlingOfThePassword (F18), the part of the command line: the password cannot be given as an argument, a password file with a mode wider than
// 0600 is refused, a file of 0600 and the standard input are accepted, the password reaches the request and is never printed.
func TestConsoleAndCliHandlingOfThePassword(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	// an argument is refused: there is no flag that takes the value
	for _, a := range [][]string{setArgs("--password", "TOPSECRET"), setArgs("--bind-password", "TOPSECRET"), setArgs("TOPSECRET")} {
		code, out, errs := e.run(a...)
		if code == ExitOK || strings.Contains(out+errs, "TOPSECRET") && !strings.Contains(strings.Join(a, " "), "TOPSECRET") {
			t.Fatalf("an argument was accepted: %d %s %s", code, out, errs)
		}
		if f.count() != 0 {
			t.Fatalf("a request was made with an argument: %v", a)
		}
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "pw")
	if err := os.WriteFile(file, []byte("TOPSECRET-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		wide := filepath.Join(dir, "wide")
		if err := os.WriteFile(wide, []byte("TOPSECRET-wide\n"), 0o644); err != nil { //nolint:gosec // the file of the test
			t.Fatal(err)
		}
		if err := os.Chmod(wide, 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, errs := e.run(setArgs("--password-file", wide)...)
		if code == ExitOK || f.count() != 0 || !strings.Contains(errs, "mode") || strings.Contains(out+errs, "TOPSECRET") {
			t.Fatalf("a wide file was accepted: %d %s %s (%d requests)", code, out, errs, f.count())
		}
	}
	code, out, errs := e.run(setArgs("--password-file", file)...)
	if code != ExitOK {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	r := f.last()
	var body map[string]any
	if err := json.Unmarshal(r.Body, &body); err != nil || body["password"] != "TOPSECRET-from-file" || body["acknowledgeClearPassword"] != true || body["bindDn"] == nil {
		t.Fatalf("%s %v", r.Body, err)
	}
	if r.Method != "PUT" || !strings.HasSuffix(r.Path, "/settings/ldap-bind-secrets/dir") {
		t.Fatalf("%s %s", r.Method, r.Path)
	}
	if strings.Contains(out+errs, "TOPSECRET") {
		t.Fatalf("the password was printed: %s %s", out, errs)
	}
	// the exposure must be acknowledged on the command line
	noAck := []string{"ldap-secret", "set", "dir", "--servers", "h", "--bind-dn", "cn=x", "--password-file", file, "--yes"}
	if code, _, _ := e.run(noAck...); code == ExitOK {
		t.Fatal("the command ran without the acknowledgement")
	}
	// the environment variable is the other source
	e.vars["KINGRES_LDAP_BIND_PASSWORD"] = "TOPSECRET-from-env"
	if code, out, errs := e.run(setArgs()...); code != ExitOK || strings.Contains(out+errs, "TOPSECRET") {
		t.Fatalf("%d %s %s", code, out, errs)
	}
	var b2 map[string]any
	_ = json.Unmarshal(f.last().Body, &b2)
	if b2["password"] != "TOPSECRET-from-env" {
		t.Fatalf("%v", b2)
	}
}
