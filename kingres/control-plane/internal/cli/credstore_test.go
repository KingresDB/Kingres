// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"regexp"
	"strings"
	"testing"
)

// The commands of the shared credential store call the five operations with the right method, path and query, and none of them has a flag or an argument that could
// carry a secret (T15).
func TestSecretCommandsCallTheStoreOperations(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	for _, c := range []struct {
		args         []string
		method, path string
	}{
		{[]string{"secret", "list"}, "GET", "/api/v1/secrets"},
		{[]string{"secret", "show", "s-1f2e"}, "GET", "/api/v1/secrets/s-1f2e"},
		{[]string{"secret", "discard", "s-1f2e", "--generation", "4", "--yes"}, "DELETE", "/api/v1/secrets/s-1f2e/staged?generation=4"},
		{[]string{"secret", "discard", "s-1f2e", "--yes"}, "DELETE", "/api/v1/secrets/s-1f2e/staged"},
		{[]string{"secret", "confirm-rotated", "s-1f2e", "--server", "b"}, "POST", "/api/v1/secrets/s-1f2e/rotation-confirmation"},
		{[]string{"secret", "rekey", "10.0.0.2"}, "POST", "/api/v1/servers/10.0.0.2/secret-store/rekey"},
	} {
		code, out, errs := e.run(c.args...)
		if code != ExitOK && !strings.Contains(strings.Join(c.args, " "), "rekey") {
			t.Errorf("%v: %d %s %s", c.args, code, out, errs)
			continue
		}
		r := f.last()
		if r.Method != c.method || r.Path != c.path {
			t.Errorf("%v: %s %s, want %s %s", c.args, r.Method, r.Path, c.method, c.path)
		}
	}
	if b := string(f.last().Body); strings.Contains(b, "password") {
		t.Errorf("a body with a password: %s", b)
	}
	// the confirmation names the server in the body
	_, _, _ = e.run("secret", "confirm-rotated", "s-1f2e", "--server", "b")
	if b := string(f.last().Body); !strings.Contains(b, `"serverId":"b"`) {
		t.Errorf("body %s", b)
	}
	// discard asks first: without --yes and without a terminal it does not call
	n := f.count()
	if code, _, _ := e.run("secret", "discard", "s-1f2e"); code == ExitOK || f.count() != n {
		t.Errorf("a discard without the confirmation went through: %d", code)
	}
}

// T15, the part of the command line for the whole CLI: no flag and no argument of any command takes a secret by value. A secret enters through --*-file, the
// environment or the standard input, never through an argument, which every process of the host can read.
func TestNoCommandTakesASecretOnTheCommandLine(t *testing.T) {
	bad := regexp.MustCompile(`(?i)(^|-)(password|passwd|secret|secret-key|access-key|private-key|shared-key|token|credential|credentials)$`)
	allowedFlags := map[string]bool{ // not values: the name of a file, a boolean, or a reference
		"password-file": true, "acknowledge-clear-password": true,
	}
	all := append(append(append(append([]Spec{}, specs...), extensionSpecs...), upgradeSpecs...), warmupSpecs...)
	for _, c := range all {
		for _, fl := range c.Flags {
			if bad.MatchString(fl.Name) && !allowedFlags[fl.Name] {
				t.Errorf("command %q has the flag --%s, which looks like it takes a secret by value", c.Name, fl.Name)
			}
		}
		for _, a := range c.Args {
			if bad.MatchString(strings.ToLower(a.Name)) {
				t.Errorf("command %q has the argument %s, which looks like a secret", c.Name, a.Name)
			}
		}
	}
}
