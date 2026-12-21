// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestExitCodesOfProblems(t *testing.T) {
	for _, c := range []struct {
		status int
		code   string
		want   int
	}{
		{400, "bad_request", ExitRejected},
		{401, "unauthenticated", ExitAuth},
		{403, "forbidden", ExitForbidden},
		{404, "not_found", ExitNotFound},
		{409, "operation_in_progress", ExitConflict},
		{410, "gone", ExitNotFound},
		{413, "chunk_too_large", ExitRejected},
		{422, "sql_error", ExitRejected},
		{429, "rate_limited", ExitUnavailable},
		{500, "internal_error", ExitUnavailable},
		{503, "leader_unavailable", ExitUnavailable},
	} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) { problem(w, c.status, c.code, "d") })
		e := newEnv(t, f)
		code, out, errs := e.run("server", "list")
		if code != c.want {
			t.Errorf("HTTP %d: exit %d, want %d", c.status, code, c.want)
		}
		if out != "" {
			t.Errorf("HTTP %d: stdout %q", c.status, out)
		}
		if !strings.Contains(errs, "HTTP "+strconv.Itoa(c.status)+" "+c.code) || !strings.Contains(errs, "request id req-1") {
			t.Errorf("HTTP %d: message %q", c.status, errs)
		}
	}
}

func TestProblemDetailsAreShown(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(422)
		w.Write([]byte(`{"type":"about:blank","title":"Unprocessable","status":422,"code":"table_not_eligible","detail":"the table cannot be distributed",
"errors":[{"field":"/distributionColumn","code":"required","message":"is required"}],
"blockers":[{"code":"no_primary_key","object":"orders","message":"the table has no primary key"}],"serverIds":["10.0.0.2","10.0.0.3"]}`))
	})
	e := newEnv(t, f)
	code, _, errs := e.run("table", "distribute", "db/s.orders", "--column", "id")
	if code != ExitRejected {
		t.Fatal(code)
	}
	for _, want := range []string{"table_not_eligible", "the table cannot be distributed", "/distributionColumn: is required", "blockers: no_primary_key orders: the table has no primary key", "serverIds: 10.0.0.2", "retry after 7s"} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing %q in\n%s", want, errs)
		}
	}
	// In JSON mode the standard error holds the problem document alone.
	code, out, errs := e.run("table", "distribute", "db/s.orders", "--column", "id", "--json")
	if code != ExitRejected || out != "" {
		t.Fatalf("exit %d out %q", code, out)
	}
	m := jsonOf(t, []byte(errs))
	if m["code"] != "table_not_eligible" {
		t.Fatalf("stderr is not the problem: %q", errs)
	}
}

func TestRetryOn503WithRetryAfter(t *testing.T) {
	var n int32
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		if atomic.AddInt32(&n, 1) <= 2 {
			w.Header().Set("Retry-After", "3")
			problem(w, 503, "leader_unavailable", "no leader")
			return
		}
		writeJSONBody(w, 200, `{"items":[]}`)
	})
	e := newEnv(t, f)
	// Without --retry the first 503 is the answer.
	if code, _, errs := e.run("server", "list"); code != ExitUnavailable || !strings.Contains(errs, "--retry") {
		t.Fatalf("no retry: %d %q", code, errs)
	}
	if f.count() != 1 || len(e.sleeps) != 0 {
		t.Fatalf("requests %d sleeps %v", f.count(), e.sleeps)
	}
	atomic.StoreInt32(&n, 0)
	code, out, errs := e.run("server", "list", "--retry", "3")
	if code != 0 {
		t.Fatalf("retry: exit %d %s", code, errs)
	}
	if f.count() != 4 || len(e.sleeps) != 2 || e.sleeps[0] != 3*time.Second {
		t.Fatalf("requests %d sleeps %v", f.count(), e.sleeps)
	}
	if !strings.Contains(errs, "trying again in 3s") || !strings.Contains(out, "(none)") {
		t.Fatalf("out %q err %q", out, errs)
	}
	// Retries run out.
	atomic.StoreInt32(&n, -100)
	before := f.count()
	if code, _, _ := e.run("server", "list", "--retry", "2"); code != ExitUnavailable || f.count()-before != 3 {
		t.Fatalf("exhausted: exit %d requests %d", code, f.count()-before)
	}
	// A 503 without Retry-After is not retried.
	f2 := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) { problem(w, 503, "service_unavailable", "x") })
	e2 := newEnv(t, f2)
	if code, _, _ := e2.run("server", "list", "--retry", "5"); code != ExitUnavailable || f2.count() != 1 {
		t.Fatalf("no header: exit %d requests %d", code, f2.count())
	}
	// A 409 is never retried, with or without the header.
	f3 := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		w.Header().Set("Retry-After", "1")
		problem(w, 409, "operation_in_progress", "x")
	})
	e3 := newEnv(t, f3)
	if code, _, _ := e3.run("server", "list", "--retry", "5"); code != ExitConflict || f3.count() != 1 {
		t.Fatalf("409: exit %d requests %d", code, f3.count())
	}
}

func TestRetryAfterParsing(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		in   string
		want time.Duration
	}{
		{"5", 5 * time.Second},
		{"0", 0},
		{"-3", 0},
		{"abc", 0},
		{now.Add(90 * time.Second).UTC().Format(http.TimeFormat), 90 * time.Second},
		{now.Add(-time.Hour).UTC().Format(http.TimeFormat), 0},
		{"99999", 5 * time.Minute},
	} {
		if got := parseRetryAfter(c.in, now); got != c.want {
			t.Errorf("%q: %s, want %s", c.in, got, c.want)
		}
	}
}

func TestConnectionFailure(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	f.srv.Close()
	code, _, errs := e.run("server", "list")
	if code != ExitConnect || !strings.Contains(errs, "kingres-cli:") {
		t.Fatalf("exit %d %q", code, errs)
	}
}

func TestNoServerGiven(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_URL")
	code, _, errs := e.run("server", "list")
	if code != ExitUsage || !strings.Contains(errs, "--url") {
		t.Fatalf("exit %d %q", code, errs)
	}
	e.vars["KINGRES_URL"] = "ftp://x"
	if code, _, _ := e.run("server", "list"); code != ExitUsage {
		t.Fatalf("bad scheme: %d", code)
	}
}

// ---- tasks and --wait ----

// taskFake answers POST with 202 and a task, and GET /tasks/7 with the states in order.
func taskFake(t *testing.T, states ...string) *fake {
	var polls int32
	return newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		if r.Method == "GET" && r.URL.Path == "/api/v1/tasks/7" {
			i := int(atomic.AddInt32(&polls, 1)) - 1
			if i >= len(states) {
				i = len(states) - 1
			}
			st := states[i]
			errPart := `null`
			pct := i * 30
			if st == "failed" {
				errPart = `{"code":"sql_error","message":"it broke"}`
			}
			if st == "done" {
				pct = 100
			}
			writeJSONBody(w, 200, `{"id":7,"kind":"database.create","state":"`+st+`","progress":{"percent":`+strconv.Itoa(pct)+`,"currentStep":"step `+st+`"},"error":`+errPart+`,"subject":{"id":"sales"},"detail":null,"cancellable":true,"createdAt":"2026-11-28T10:00:00Z","updatedAt":"2026-11-28T10:00:01Z","createdBy":"root_admin"}`)
			return
		}
		w.Header().Set("Location", "/api/v1/tasks/7")
		writeJSONBody(w, 202, `{"id":7,"kind":"database.create","state":"pending","progress":{"percent":0},"error":null,"subject":{"id":"sales"},"detail":null,"cancellable":true,"createdAt":"2026-11-28T10:00:00Z","updatedAt":"2026-11-28T10:00:00Z","createdBy":"root_admin"}`)
	})
}

func TestAsyncWithoutWaitPrintsTheTask(t *testing.T) {
	f := taskFake(t, "done")
	e := newEnv(t, f)
	code, out, _ := e.run("database", "create", "sales")
	if code != 0 || !strings.Contains(out, "task 7 (database.create) pending") || !strings.Contains(out, "kingres-cli task wait 7") {
		t.Fatalf("%d %q", code, out)
	}
	if f.count() != 1 {
		t.Fatal("polled without --wait")
	}
	code, out, _ = e.run("database", "create", "sales", "--json")
	if code != 0 || jsonOf(t, []byte(out))["id"].(float64) != 7 {
		t.Fatalf("json: %d %q", code, out)
	}
}

func TestWaitFollowsTheTask(t *testing.T) {
	f := taskFake(t, "pending", "running", "running", "done")
	e := newEnv(t, f)
	code, out, errs := e.run("database", "create", "sales", "--wait")
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	if !strings.Contains(out, "done") || !strings.Contains(out, "100%") {
		t.Fatalf("final view %q", out)
	}
	// Progress lines go to the standard error, one per change.
	if n := strings.Count(errs, "task 7 "); n != 4 {
		t.Fatalf("progress lines %d:\n%s", n, errs)
	}
	// The poll interval grows.
	if len(e.sleeps) != 3 || e.sleeps[1] <= e.sleeps[0] {
		t.Fatalf("sleeps %v", e.sleeps)
	}
	// --quiet hides the lines.
	f2 := taskFake(t, "running", "done")
	e2 := newEnv(t, f2)
	if _, _, errs := e2.run("database", "create", "sales", "--wait", "--quiet"); errs != "" {
		t.Fatalf("quiet: %q", errs)
	}
}

func TestWaitOutcomes(t *testing.T) {
	// Failed.
	e := newEnv(t, taskFake(t, "running", "failed"))
	code, out, errs := e.run("database", "create", "sales", "--wait")
	if code != ExitTaskFailed || !strings.Contains(out, "it broke") || !strings.Contains(errs, "task 7 failed") {
		t.Fatalf("failed: %d\n%s\n%s", code, out, errs)
	}
	// Failed, JSON: the task is the output.
	e = newEnv(t, taskFake(t, "failed"))
	code, out, _ = e.run("task", "wait", "7", "--json")
	if code != ExitTaskFailed || jsonOf(t, []byte(out))["state"] != "failed" {
		t.Fatalf("failed json: %d %q", code, out)
	}
	// Paused.
	e = newEnv(t, taskFake(t, "paused"))
	if code, _, errs := e.run("task", "wait", "7"); code != ExitTaskFailed || !strings.Contains(errs, "paused") {
		t.Fatalf("paused: %d %q", code, errs)
	}
	// Timeout: the task stays running; the real timer is short and the fake sleep is real.
	f := taskFake(t, "running")
	e = newEnv(t, f)
	start := time.Now()
	code, _, errs = e.runReal("task", "wait", "7", "--wait-timeout", "150ms")
	if code != ExitTimeout || !strings.Contains(errs, "goes on") {
		t.Fatalf("timeout: %d %q", code, errs)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the timeout did not stop the wait")
	}
	// A task that does not exist.
	f = newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) { problem(w, 404, "not_found", "no task") })
	e = newEnv(t, f)
	if code, _, _ := e.run("task", "wait", "99"); code != ExitNotFound {
		t.Fatalf("missing task: %d", code)
	}
}

// runReal runs with a real sleep of a few milliseconds between polls.
func (e *env) runReal(args ...string) (int, string, string) {
	e.t.Helper()
	var out, errb strings.Builder
	app := &App{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb,
		Getenv:       func(k string) string { return e.vars[k] },
		Sleep:        func(ctx context.Context, d time.Duration) error { time.Sleep(5 * time.Millisecond); return ctx.Err() },
		PollInterval: time.Millisecond,
	}
	code := Main(context.Background(), app, args)
	return code, out.String(), errb.String()
}

func TestInterruptWhileWaiting(t *testing.T) {
	f := taskFake(t, "running")
	e := newEnv(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	var out, errb strings.Builder
	app := &App{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Getenv: func(k string) string { return e.vars[k] },
		Sleep: func(c context.Context, d time.Duration) error { cancel(); return c.Err() }, PollInterval: time.Millisecond}
	code := Main(ctx, app, []string{"task", "wait", "7"})
	if code != ExitCanceled || !strings.Contains(errb.String(), "goes on") {
		t.Fatalf("exit %d %q", code, errb.String())
	}
}

func TestStaleTokenForAnotherServerIsNotSent(t *testing.T) {
	f := newFake(t, nil)
	e := newEnv(t, f)
	delete(e.vars, "KINGRES_TOKEN")
	cf := &ConfigFile{Current: "default", Profiles: map[string]Profile{"default": {URL: "https://other.example:8091", Token: "other-token", Username: "x"}}}
	if err := cf.Save(e.vars["KINGRES_CONFIG"]); err != nil {
		t.Fatal(err)
	}
	e.run("server", "list")
	if got := f.last().Header.Get("Authorization"); got != "" {
		t.Fatalf("the token of another server was sent: %q", got)
	}
	// For its own server it is used.
	cf.Profiles["default"] = Profile{URL: f.srv.URL, Token: "mine", Username: "x"}
	cf.Save(e.vars["KINGRES_CONFIG"])
	e.run("server", "list")
	if got := f.last().Header.Get("Authorization"); got != "Bearer mine" {
		t.Fatalf("authorization %q", got)
	}
	// An expired login is reported instead of being sent.
	cf.Profiles["default"] = Profile{URL: f.srv.URL, Token: "mine", Username: "x", ExpiresAt: "2026-11-28T11:00:00Z"}
	cf.Save(e.vars["KINGRES_CONFIG"])
	n := f.count()
	code, _, errs := e.run("server", "list")
	if code != ExitAuth || !strings.Contains(errs, "expired") || f.count() != n {
		t.Fatalf("expired: %d %q", code, errs)
	}
}

// A restart of the instance that hosts the system database makes GET /tasks/{id} answer 503 system_database_stopped for a few polls; --wait
// keeps following and reports the real end state (issue 109).
func TestWaitFollowsThroughTheStoppedSystemDatabase(t *testing.T) {
	var polls int32
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		if r.Method == "GET" && r.URL.Path == "/api/v1/tasks/7" {
			n := atomic.AddInt32(&polls, 1)
			switch {
			case n == 1:
				writeJSONBody(w, 200, `{"id":7,"kind":"config.restart","state":"running","progress":{"percent":0,"currentStep":"stop"},"error":null}`)
			case n <= 4:
				problem(w, 503, "system_database_stopped", "The instance that hosts the system database is stopped.")
			default:
				writeJSONBody(w, 200, `{"id":7,"kind":"config.restart","state":"done","progress":{"percent":100,"currentStep":"done"},"error":null}`)
			}
			return
		}
		w.Header().Set("Location", "/api/v1/tasks/7")
		writeJSONBody(w, 202, `{"id":7,"kind":"config.restart","state":"pending","progress":{"percent":0},"error":null}`)
	})
	e := newEnv(t, f)
	code, out, errs := e.run("database", "create", "sales", "--wait")
	if code != 0 || !strings.Contains(out, "done") {
		t.Fatalf("exit %d\n%s\n%s", code, out, errs)
	}
	if n := strings.Count(errs, "cannot answer now (503 system_database_stopped)"); n != 1 {
		t.Fatalf("the note must appear once, got %d:\n%s", n, errs)
	}
	// The task ends failed after the window: the real end state is reported.
	polls = 0
	f2 := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		if n := atomic.AddInt32(&polls, 1); n == 1 {
			problem(w, 503, "system_database_stopped", "stopped")
			return
		}
		writeJSONBody(w, 200, `{"id":7,"kind":"config.restart","state":"failed","progress":{"percent":50},"error":{"code":"sql_error","message":"it broke"}}`)
	})
	e2 := newEnv(t, f2)
	if code, out, _ := e2.run("task", "wait", "7"); code != ExitTaskFailed || !strings.Contains(out, "it broke") {
		t.Fatalf("failed after the window: %d %q", code, out)
	}
}

// The wait stops at --wait-timeout when the server keeps answering 503; other problems and a wrong address still end it at once.
func TestWaitTransientAnswersAreBoundedAndOthersEndIt(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		problem(w, 503, "system_database_stopped", "stopped")
	})
	e := newEnv(t, f)
	start := time.Now()
	code, _, errs := e.runReal("task", "wait", "7", "--wait-timeout", "150ms")
	if code != ExitTimeout || !strings.Contains(errs, "goes on") {
		t.Fatalf("timeout: %d %q", code, errs)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the timeout did not stop the wait")
	}
	f = newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) {
		problem(w, 503, "node_uninitialized", "no cluster")
	})
	e = newEnv(t, f)
	if code, _, _ := e.run("task", "wait", "7"); code != ExitUnavailable || f.count() != 1 {
		t.Fatalf("node_uninitialized: %d, %d requests", code, f.count())
	}
	f = newFake(t, func(w http.ResponseWriter, r *http.Request, b []byte) { problem(w, 500, "internal", "bug") })
	e = newEnv(t, f)
	if code, _, _ := e.run("task", "wait", "7"); code != ExitUnavailable || f.count() != 1 {
		t.Fatalf("500: %d, %d requests", code, f.count())
	}
}
