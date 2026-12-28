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

// A fence marker beside a lease that this kingresd never lost was written by the watchdog: the start of the primary says so. After a loss that
// kingresd saw itself the line does not come.
func TestAStartAfterTheWatchdogStoppedThePrimaryIsLogged(t *testing.T) {
	const line = "had been stopped by the lease watchdog"
	for _, lost := range []bool{false, true} {
		var out bytes.Buffer
		r := newRig(t, []string{"a"}, true)
		r.m.c.Log = slog.New(slog.NewTextHandler(&out, nil))
		ctx := context.Background()
		r.m.Renew(ctx)
		if err := os.WriteFile(FencedPath(r.m.c.Dir, 1), []byte("fenced\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.m.startPrimary(ctx, 1, lost)
		if Waiting(r.m.c.Dir, 1) {
			t.Fatalf("lost=%v: the primary was not started: %s", lost, out.String())
		}
		if got := strings.Contains(out.String(), line); got == lost {
			t.Fatalf("lost=%v: the line of the watchdog is there: %v\n%s", lost, got, out.String())
		}
	}
}
