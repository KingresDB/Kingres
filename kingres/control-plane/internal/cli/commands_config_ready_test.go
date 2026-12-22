// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func readinessDoc(result string, outstanding string) string {
	return `{"result":"` + result + `","basedOnRevision":5,"observedAt":"2026-12-22T10:00:00Z","detail":null,
		"changes":[{"changeId":7,"revision":5,"taskId":9,"name":"kingres_shard.serializable_across_groups","level":"cluster","scopeId":null,"requestedValue":"refuse","result":"` + result + `","supersededBy":null,"sessionEffect":"followReload"}],
		"servers":[{"serverId":"a","result":"ready","observedAt":"2026-12-22T10:00:00Z","appliedRevision":5,"items":[{"changeId":7,"state":"effective","requestedValue":"refuse","effectiveValue":"refuse","overriddenBy":null,"detail":null}],"instances":[]},
		{"serverId":"b","result":"` + result + `","observedAt":"2026-12-22T10:00:00Z","appliedRevision":4,"items":[{"changeId":7,"state":"waiting","requestedValue":"refuse","effectiveValue":"warn","overriddenBy":null,"detail":"has not reloaded"}],"instances":[]}],
		"outstanding":[` + outstanding + `],"primaries":[],"coverage":{"freshConnections":"assessed","existingSessions":"followReload","sessionRenewalRequired":false,"notAssessed":["role level settings are not read"]}}`
}

func TestConfigReadyNeedsOneSelector(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	if code, _, _ := e.run("config", "ready"); code != ExitUsage {
		t.Errorf("no selector: %d", code)
	}
	if code, _, _ := e.run("config", "ready", "--change", "1", "--task", "2"); code != ExitUsage {
		t.Errorf("two selectors: %d", code)
	}
}

func TestConfigReadyReadyExitsZeroAndSendsTheScope(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		writeJSONBody(w, 200, readinessDoc("ready", ""))
	})
	e := newEnv(t, f)
	code, out, errs := e.run("config", "ready", "--change", "7", "--servers", "a,b", "--database", "sales")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errs)
	}
	p := f.last().Path
	for _, want := range []string{"/config/readiness?", "changeId=7", "serverIds=a%2Cb", "database=sales"} {
		if !strings.Contains(p, want) {
			t.Errorf("request %q lacks %q", p, want)
		}
	}
	for _, want := range []string{"result  ready", "kingres_shard.serializable_across_groups", "not assessed", "open sessions: followReload"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestConfigReadyWithoutWaitAsksOnceAndNotReadyExits11(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		writeJSONBody(w, 200, readinessDoc("notReady", `{"serverId":"b","state":"waiting"}`))
	})
	e := newEnv(t, f)
	code, out, errs := e.run("config", "ready", "--task", "9")
	if code != ExitTimeout || f.count() != 1 {
		t.Fatalf("exit %d after %d calls", code, f.count())
	}
	if !strings.Contains(out, "b") || !strings.Contains(errs, "b waiting") {
		t.Errorf("out %q err %q", out, errs)
	}
}

func TestConfigReadyWaitPollsUntilReady(t *testing.T) {
	var n atomic.Int32
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if n.Add(1) < 3 {
			writeJSONBody(w, 200, readinessDoc("notReady", `{"serverId":"b","state":"waiting"}`))
			return
		}
		writeJSONBody(w, 200, readinessDoc("ready", ""))
	})
	e := newEnv(t, f)
	code, out, _ := e.run("config", "ready", "--revision", "5", "--wait")
	if code != 0 || f.count() != 3 || len(e.sleeps) != 2 {
		t.Fatalf("exit %d, %d calls, %d sleeps", code, f.count(), len(e.sleeps))
	}
	if !strings.Contains(out, "result  ready") || strings.Contains(out, "result  notReady") {
		t.Errorf("only the final answer is printed:\n%s", out)
	}
}

func TestConfigReadyWaitStopsAtOnceWhenBlockedOrSuperseded(t *testing.T) {
	for _, res := range []string{"blocked", "superseded"} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
			writeJSONBody(w, 200, readinessDoc(res, `{"serverId":"b","state":"overridden"}`))
		})
		e := newEnv(t, f)
		code, _, errs := e.run("config", "ready", "--change", "7", "--wait")
		if code != ExitNotReady || f.count() != 1 || len(e.sleeps) != 0 {
			t.Errorf("%s: exit %d, %d calls", res, code, f.count())
		}
		if !strings.Contains(errs, res) || !strings.Contains(errs, "b overridden") {
			t.Errorf("%s: %q", res, errs)
		}
	}
}

func TestConfigReadyWaitTimeoutListsTheOutstandingServers(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		writeJSONBody(w, 200, readinessDoc("unknown", `{"serverId":"b","state":"unreachable"}`))
	})
	e := newEnv(t, f)
	code, out, errs := e.run("config", "ready", "--change", "7", "--wait", "--wait-timeout", "1ns")
	if code != ExitTimeout {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !strings.Contains(errs, "b unreachable") || !strings.Contains(out, "result  unknown") {
		t.Errorf("out %q err %q", out, errs)
	}
}

func TestConfigReadyJSONPrintsTheAnswer(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		writeJSONBody(w, 200, readinessDoc("ready", ""))
	})
	e := newEnv(t, f)
	code, out, _ := e.run("config", "ready", "--change", "7", "--json")
	if code != 0 || !strings.Contains(out, `"result"`) || !strings.Contains(out, `"coverage"`) {
		t.Errorf("exit %d: %s", code, out)
	}
}

// A 503 during a leader change does not end --wait: it is asked again until the result is final (issue 117, review L8).
func TestConfigReadyWaitAsksAgainAfterATransientError(t *testing.T) {
	var n atomic.Int32
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ []byte) {
		switch n.Add(1) {
		case 1:
			writeJSONBody(w, 200, readinessDoc("notReady", `{"serverId":"b","state":"waiting"}`))
		case 2:
			problem(w, 503, "leader_unavailable", "no leader")
		default:
			writeJSONBody(w, 200, readinessDoc("ready", ""))
		}
	})
	e := newEnv(t, f)
	code, _, errs := e.run("config", "ready", "--revision", "5", "--wait")
	if code != 0 || f.count() != 3 {
		t.Fatalf("exit %d after %d calls: %s", code, f.count(), errs)
	}
	if !strings.Contains(errs, "asking again") {
		t.Errorf("no note: %q", errs)
	}
}
