// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func networkFake(t *testing.T, current string) *fake {
	t.Helper()
	return newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/settings/network-access") {
			writeJSONBody(w, 200, current)
			return
		}
		writeJSONBody(w, 200, `{}`)
	})
}

func sentBody(t *testing.T, f *fake) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(f.last().Body, &m); err != nil {
		t.Fatalf("%v: %s", err, f.last().Body)
	}
	return m
}

// "network set" replaces the whole rule set, and a request without tlsRequired turns the requirement of TLS off: without --tls-required the command reads the setting that
// the cluster has and sends it back; the flag, given either way, is what is sent.
func TestNetworkSetKeepsTheTLSRequirementUnlessTheFlagIsGiven(t *testing.T) {
	for _, c := range []struct {
		name    string
		current string
		args    []string
		want    any
		reads   bool
	}{
		{"on, flag left out", `{"revision":3,"tlsRequired":true,"rules":[],"applyStatus":{}}`, nil, true, true},
		{"off, flag left out", `{"revision":3,"tlsRequired":false,"rules":[]}`, nil, false, true},
		{"on, turned off", `{"revision":3,"tlsRequired":true,"rules":[]}`, []string{"--tls-required=false"}, false, false},
		{"off, turned on", `{"revision":3,"tlsRequired":false,"rules":[]}`, []string{"--tls-required"}, true, false},
		{"on, named in --data", `{"revision":3,"tlsRequired":true,"rules":[]}`, []string{"--data", `{"tlsRequired":false}`}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := networkFake(t, c.current)
			e := newEnv(t, f)
			args := append([]string{"network", "set", "--revision", "3", "--rules", "[]", "--yes"}, c.args...)
			if code, _, errs := e.run(args...); code != 0 {
				t.Fatalf("exit %d: %s", code, errs)
			}
			if got := sentBody(t, f)["tlsRequired"]; got != c.want {
				t.Errorf("sent tlsRequired %v, want %v", got, c.want)
			}
			if (f.count() == 2) != c.reads {
				t.Errorf("%d requests, reads the setting: %v", f.count(), c.reads)
			}
		})
	}
	// a setting that cannot be read stops the command: nothing is sent that would turn the requirement off by a guess
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.Method == "GET" {
			problem(w, 503, "service_unavailable", "down")
			return
		}
		writeJSONBody(w, 200, `{}`)
	})
	e := newEnv(t, f)
	if code, _, _ := e.run("network", "set", "--revision", "3", "--rules", "[]", "--yes"); code == 0 {
		t.Error("the command went on without the current setting")
	}
	for _, r := range f.reqs {
		if r.Method == "PUT" {
			t.Errorf("a PUT was sent: %s", r.Body)
		}
	}
}

// A request that only checks (--dry-run true) changes nothing and asks nothing.
func TestNetworkSetDryRunDoesNotAsk(t *testing.T) {
	f := networkFake(t, `{"revision":3,"tlsRequired":true,"rules":[]}`)
	e := newEnv(t, f)
	e.tty = true
	if code, _, errs := e.run("network", "set", "--dry-run", "true", "--revision", "3", "--rules", "[]"); code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if got := f.last(); got.Method != "PUT" || !strings.Contains(got.Path, "dryRun=true") {
		t.Fatalf("%+v", got)
	}
}
