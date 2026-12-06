// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const trustedSettings = `{"defaultReplicaCount":1,"analytics":{"allowNonSuperuserOwners":true,"trustedOwners":["wallet_migrator","old_role"],
 "trustedOwnersInfo":[{"name":"wallet_migrator","exists":true,"canLogin":true,"identity":"ok","members":["alice"]},
 {"name":"old_role","exists":false,"canLogin":false,"identity":"missing","members":[]}]}}`

func trustedFake(t *testing.T) *fake {
	return newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) { writeJSONBody(w, 200, trustedSettings) })
}

func TestTrustedOwnersListGolden(t *testing.T) {
	e := newEnv(t, trustedFake(t))
	for _, c := range []struct {
		name string
		args []string
	}{
		{"trusted-owners-list", []string{"settings", "trusted-owners", "list"}},
		{"cluster-settings", []string{"cluster", "settings"}},
	} {
		code, out, errs := e.run(c.args...)
		if code != 0 {
			t.Fatalf("%s: exit %d %s", c.name, code, errs)
		}
		golden(t, c.name+".txt", out)
		code, out, _ = e.run(append(c.args, "--json")...)
		if code != 0 {
			t.Fatal(code)
		}
		golden(t, c.name+".json", out)
	}
}

func lastBody(t *testing.T, f *fake) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(f.last().Body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestTrustedOwnersAddBodyAndConfirmation(t *testing.T) {
	f := trustedFake(t)
	e := newEnv(t, f)
	// --yes does not confirm an add, and nothing is sent
	code, _, errs := e.run("settings", "trusted-owners", "add", "wallet_migrator", "--yes")
	if code != ExitUsage || !strings.Contains(errs, "--confirm") || f.count() != 0 {
		t.Fatalf("exit %d %q, %d requests", code, errs, f.count())
	}
	// a confirmation that misses a role is refused
	code, _, _ = e.run("settings", "trusted-owners", "add", "a", "b", "--confirm", "a")
	if code != ExitUsage || f.count() != 0 {
		t.Fatalf("exit %d, %d requests", code, f.count())
	}
	code, _, errs = e.run("settings", "trusted-owners", "add", "a", "b", "--confirm", "a,b", "--allow-group-role", "--confirm-differences", "a")
	if code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	r := f.last()
	if r.Method != "PATCH" || r.Path != "/api/v1/settings/cluster" {
		t.Fatalf("%s %s", r.Method, r.Path)
	}
	to := lastBody(t, f)["analytics"].(map[string]any)["trustedOwners"].(map[string]any)
	if len(to["add"].([]any)) != 2 || to["allowGroupRole"] != true || to["remove"] != nil || fmt.Sprint(to["confirmDifferences"]) != "[a]" {
		t.Errorf("body %v", to)
	}
	// typed in a terminal
	e.tty, e.stdin = true, "x\n"
	code, _, errs = e.run("settings", "trusted-owners", "add", "wallet_migrator")
	if code != ExitCanceled {
		t.Fatalf("a wrong name typed: exit %d %s", code, errs)
	}
	e.stdin = "wallet_migrator\n"
	n := f.count()
	if code, _, errs = e.run("settings", "trusted-owners", "add", "wallet_migrator"); code != 0 || f.count() != n+1 {
		t.Fatalf("typed: exit %d %s", code, errs)
	}
}

func TestTrustedOwnersRemoveBody(t *testing.T) {
	f := trustedFake(t)
	e := newEnv(t, f)
	if code, _, _ := e.run("settings", "trusted-owners", "remove", "old_role"); code != ExitUsage || f.count() != 0 {
		t.Fatalf("a remove without --yes: exit %d", code)
	}
	if code, _, errs := e.run("settings", "trusted-owners", "remove", "old_role", "--yes"); code != 0 {
		t.Fatalf("exit %d %s", code, errs)
	}
	to := lastBody(t, f)["analytics"].(map[string]any)["trustedOwners"].(map[string]any)
	if r := to["remove"].([]any); len(r) != 1 || r[0] != "old_role" || to["add"] != nil {
		t.Errorf("body %v", to)
	}
}
