// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package lease

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The lease file is replaced as a whole, stays private to the service user and leaves no temporary file behind, also when the replacement fails.
func TestTheLeaseFileIsReplacedAsAWhole(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "lease.json")
	for _, text := range []string{`{"seq":1,"validMs":4200}`, `{"seq":2,"validMs":7}`} {
		if err := writeVolatile(p, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(p); err != nil || string(b) != text {
			t.Fatalf("%q %v, want %q", b, err, text)
		}
	}
	if st, err := os.Stat(p); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v, want mode 0600", st.Mode(), err)
	}
	blocked := filepath.Join(dir, "adirectory")
	if err := os.MkdirAll(filepath.Join(blocked, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeVolatile(blocked, []byte("{}")); err == nil {
		t.Fatal("a directory was replaced")
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 2 {
		t.Fatalf("%v %v, want the lease file and the directory only", ents, err)
	}
}

// The start of a primary that the watchdog had stopped says so; after a fence by kingresd, of this process or of an earlier one, it does not.
func TestAStartAfterTheWatchdogStoppedThePrimaryIsLogged(t *testing.T) {
	const line = "had been stopped by the lease watchdog"
	for text, want := range map[string]bool{WatchdogFence: true, "fenced\n": false} {
		var out bytes.Buffer
		r := newRig(t, []string{"a"}, true)
		r.m.c.Log = slog.New(slog.NewTextHandler(&out, nil))
		ctx := context.Background()
		r.m.Renew(ctx)
		if err := os.WriteFile(FencedPath(r.m.c.Dir, 1), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		r.m.startPrimary(ctx, 1, false)
		if Waiting(r.m.c.Dir, 1) {
			t.Fatalf("%q: the primary was not started: %s", text, out.String())
		}
		if got := strings.Contains(out.String(), line); got != want {
			t.Fatalf("%q: the line of the watchdog is there: %v\n%s", text, got, out.String())
		}
	}
}
