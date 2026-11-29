// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files")

// seen is one request the fake server received.
type seen struct {
	Method string
	Path   string // path and query, as sent
	Header http.Header
	Body   []byte
}

// fake is a fake kingresd: it records the requests and answers with a handler.
type fake struct {
	t    *testing.T
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []seen
	// h answers; the default answers 200 {}.
	h func(w http.ResponseWriter, r *http.Request, body []byte)
}

func newFake(t *testing.T, h func(w http.ResponseWriter, r *http.Request, body []byte)) *fake {
	t.Helper()
	f := &fake{t: t, h: h}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, seen{r.Method, r.URL.RequestURI(), r.Header.Clone(), body})
		f.mu.Unlock()
		if f.h != nil {
			f.h(w, r, body)
			return
		}
		writeJSONBody(w, 200, `{}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func writeJSONBody(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, body)
}

func problem(w http.ResponseWriter, status int, code, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	b, _ := json.Marshal(map[string]any{"type": "about:blank", "title": http.StatusText(status), "status": status, "code": code, "detail": detail, "requestId": "req-1"})
	w.Write(b)
}

func (f *fake) last() seen {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		f.t.Fatal("the server saw no request")
	}
	return f.reqs[len(f.reqs)-1]
}

func (f *fake) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.reqs) }

// env is one CLI environment: a config directory, an environment, a fake terminal.
type env struct {
	t      *testing.T
	f      *fake
	dir    string
	vars   map[string]string
	stdin  string
	tty    bool
	pass   string
	sleeps []time.Duration
	clock  time.Time
}

func newEnv(t *testing.T, f *fake) *env {
	t.Helper()
	dir := t.TempDir()
	return &env{t: t, f: f, dir: dir, vars: map[string]string{"KINGRES_CONFIG": filepath.Join(dir, "cli.json"), "KINGRES_URL": f.srv.URL, "KINGRES_TOKEN": "tok-123"}, clock: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
}

// run runs the CLI and returns the exit code and the two outputs.
func (e *env) run(args ...string) (int, string, string) {
	e.t.Helper()
	var out, errb bytes.Buffer
	app := &App{
		Stdin:  strings.NewReader(e.stdin),
		Stdout: &out,
		Stderr: &errb,
		Getenv: func(k string) string { return e.vars[k] },
		Sleep: func(ctx context.Context, d time.Duration) error {
			e.sleeps = append(e.sleeps, d)
			e.clock = e.clock.Add(d)
			return ctx.Err()
		},
		PollInterval: time.Second,
		IsTerminal:   func() bool { return e.tty },
		ReadPassword: func(_ context.Context, prompt string, w io.Writer) (string, error) {
			io.WriteString(w, prompt)
			return e.pass, nil
		},
		Now: func() time.Time { return e.clock },
	}
	code := Main(context.Background(), app, args)
	return code, out.String(), errb.String()
}

// golden compares text with testdata/golden/<name>; -update writes it.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if _, err := os.Stat(filepath.Dir(path)); err != nil && !*update {
		// A prebuilt test binary that runs outside the tree: run-integration.ps1 stages the files in KINGRES_TEST_BIN/cli-golden.
		if bin := os.Getenv("KINGRES_TEST_BIN"); bin != "" {
			path = filepath.Join(bin, "cli-golden", name)
		}
	}
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run the test with -update to make it)", err)
	}
	if strings.ReplaceAll(string(want), "\r\n", "\n") != got {
		t.Fatalf("output differs from %s:\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

// jsonOf decodes a request body.
func jsonOf(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not JSON: %q: %v", b, err)
	}
	return m
}

// normJSON re-encodes a document with sorted members so that two can be compared.
func normJSON(t *testing.T, b []byte) []byte {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("not JSON: %q: %v", b, err)
	}
	out, _ := json.Marshal(v)
	return out
}
