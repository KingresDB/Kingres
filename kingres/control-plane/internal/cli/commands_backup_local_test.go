// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type ranBinary struct {
	path string
	args []string
}

func captureKingresd(t *testing.T) *[]ranBinary {
	var got []ranBinary
	old := kingresdRun
	kingresdRun = func(path string, args []string, stdout, stderr io.Writer, env []string) error {
		got = append(got, ranBinary{path, args})
		io.WriteString(stdout, "instance 3: done\n")
		return nil
	}
	t.Cleanup(func() { kingresdRun = old })
	return &got
}

func TestTheLocalExitsRunTheServerBinary(t *testing.T) {
	ran := captureKingresd(t)
	e := newEnv(t, newFake(t, nil))
	code, out, errs := e.run("backup", "archive", "abandon", "--local", "--instance", "3", "--reason", "the disk is full", "--confirm", "3 abandon", "--kingresd", "/opt/kingres/bin/kingresd", "--data-dir", "/var/lib/kingres")
	if code != 0 || !strings.Contains(out, "instance 3: done") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	want := []string{"-abandon-archive", "3", "-confirm", "3 abandon", "-reason", "the disk is full", "-data-dir", "/var/lib/kingres"}
	if len(*ran) != 1 || (*ran)[0].path != "/opt/kingres/bin/kingresd" || !reflect.DeepEqual((*ran)[0].args, want) {
		t.Fatalf("%+v", *ran)
	}
	if e.f.count() != 0 {
		t.Fatal("a local exit called the server over HTTP")
	}
	*ran = nil
	if code, _, errs := e.run("backup", "summaries", "off", "--local", "--instance", "7", "--reason", "lag", "--confirm", "7 summaries-off", "--kingresd", "k"); code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	if len(*ran) != 1 || (*ran)[0].args[0] != "-summaries-off" || (*ran)[0].args[1] != "7" {
		t.Fatalf("%+v", *ran)
	}
}

func TestTheLocalExitsAskForWhatTheyNeed(t *testing.T) {
	ran := captureKingresd(t)
	e := newEnv(t, newFake(t, nil))
	for name, args := range map[string][]string{
		"no --local":      {"backup", "archive", "abandon", "--instance", "3", "--reason", "x", "--confirm", "3 abandon", "--kingresd", "k"},
		"no instance":     {"backup", "archive", "abandon", "--local", "--reason", "x", "--confirm", "3 abandon", "--kingresd", "k"},
		"no reason":       {"backup", "archive", "abandon", "--local", "--instance", "3", "--confirm", "3 abandon", "--kingresd", "k"},
		"no confirm":      {"backup", "archive", "abandon", "--local", "--instance", "3", "--reason", "x", "--kingresd", "k"},
		"wrong confirm":   {"backup", "archive", "abandon", "--local", "--instance", "3", "--reason", "x", "--confirm", "abandon", "--kingresd", "k"},
		"other word":      {"backup", "archive", "abandon", "--local", "--instance", "3", "--reason", "x", "--confirm", "3 summaries-off", "--kingresd", "k"},
		"summaries wrong": {"backup", "summaries", "off", "--local", "--instance", "3", "--reason", "x", "--confirm", "3 abandon", "--kingresd", "k"},
	} {
		if code, _, _ := e.run(args...); code == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(*ran) != 0 {
		t.Fatalf("a refused command ran the server binary: %+v", *ran)
	}
	// on a terminal the confirmation is typed
	e.tty, e.stdin = true, "3 abandon\n"
	if code, _, errs := e.run("backup", "archive", "abandon", "--local", "--instance", "3", "--reason", "x", "--kingresd", "k"); code != 0 || len(*ran) != 1 {
		t.Fatalf("%d %q %d", code, errs, len(*ran))
	}
	*ran = nil
	e.stdin = "yes\n"
	if code, _, _ := e.run("backup", "archive", "abandon", "--local", "--instance", "3", "--reason", "x", "--kingresd", "k"); code == 0 || len(*ran) != 0 {
		t.Fatalf("an answer that is not the typed confirmation was taken")
	}
}

func TestTheLocalStatusReadsTheAlarmFile(t *testing.T) {
	e := newEnv(t, newFake(t, nil))
	dir := t.TempDir()
	code, out, _ := e.run("backup", "status", "--local", "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "no local alarm") {
		t.Fatalf("%d %q", code, out)
	}
	if err := os.MkdirAll(filepath.Join(dir, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "backup", "alarm.json"), []byte(`{"host":"s1","findings":[{"Kind":"archiveBehindCritical"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, out, _ := e.run("backup", "status", "--local", "--data-dir", dir); code != 0 || !strings.Contains(out, "archiveBehindCritical") {
		t.Fatalf("%d %q", code, out)
	}
	if e.f.count() != 0 {
		t.Fatal("the local status called the server")
	}
	// without --local it is still the call of the server
	if code, _, _ := e.run("backup", "status"); code != 0 || e.f.count() != 1 {
		t.Fatalf("%d %d", code, e.f.count())
	}
}

func TestTheLocalRestoreRollbackRunsTheServerBinary(t *testing.T) {
	ran := captureKingresd(t)
	e := newEnv(t, newFake(t, nil))
	code, out, errs := e.run("backup", "restore", "rollback-local", "--restore", "12", "--reason", "the replay of group 1 failed", "--confirm", "12 rollback", "--kingresd", "/opt/kingres/bin/kingresd", "--data-dir", "/var/lib/kingres")
	if code != 0 || !strings.Contains(out, "done") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	want := []string{"-rollback-restore", "12", "-confirm", "12 rollback", "-reason", "the replay of group 1 failed", "-data-dir", "/var/lib/kingres"}
	if len(*ran) != 1 || (*ran)[0].path != "/opt/kingres/bin/kingresd" || !reflect.DeepEqual((*ran)[0].args, want) {
		t.Fatalf("%+v", *ran)
	}
	if e.f.count() != 0 {
		t.Fatal("the local rollback called the server over HTTP")
	}
}

func TestTheLocalRestoreRollbackAsksForWhatItNeeds(t *testing.T) {
	ran := captureKingresd(t)
	e := newEnv(t, newFake(t, nil))
	for name, args := range map[string][]string{
		"no restore":    {"backup", "restore", "rollback-local", "--reason", "x", "--confirm", "12 rollback", "--kingresd", "k"},
		"no reason":     {"backup", "restore", "rollback-local", "--restore", "12", "--confirm", "12 rollback", "--kingresd", "k"},
		"no confirm":    {"backup", "restore", "rollback-local", "--restore", "12", "--reason", "x", "--kingresd", "k"},
		"wrong confirm": {"backup", "restore", "rollback-local", "--restore", "12", "--reason", "x", "--confirm", "13 rollback", "--kingresd", "k"},
		"another word":  {"backup", "restore", "rollback-local", "--restore", "12", "--reason", "x", "--confirm", "12 abandon", "--kingresd", "k"},
	} {
		if code, _, _ := e.run(args...); code == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(*ran) != 0 {
		t.Fatalf("a refused command ran the server binary: %+v", *ran)
	}
	e.tty, e.stdin = true, "12 rollback\n"
	if code, _, errs := e.run("backup", "restore", "rollback-local", "--restore", "12", "--reason", "x", "--kingresd", "k"); code != 0 || len(*ran) != 1 {
		t.Fatalf("%d %q %d", code, errs, len(*ran))
	}
}

// resume-local starts kingresd with the confirmation of a resume, and nothing without it.
func TestBackupRestoreResumeLocal(t *testing.T) {
	ran := captureKingresd(t)
	e := newEnv(t, newFake(t, nil))
	code, _, errs := e.run("backup", "restore", "resume-local", "--restore", "12", "--reason", "the server is back", "--confirm", "12 resume", "--kingresd", "/opt/kingres/bin/kingresd", "--data-dir", "/var/lib/kingres")
	if code != 0 || len(*ran) != 1 {
		t.Fatalf("%d %s %v", code, errs, *ran)
	}
	want := "-resume-restore 12 -confirm 12 resume -reason the server is back -data-dir /var/lib/kingres"
	if got := strings.Join((*ran)[0].args, " "); got != want {
		t.Fatalf("%q", got)
	}
	for name, args := range map[string][]string{
		"no confirm":    {"--restore", "12", "--reason", "x"},
		"wrong confirm": {"--restore", "12", "--reason", "x", "--confirm", "12 rollback"},
		"no reason":     {"--restore", "12", "--confirm", "12 resume"},
	} {
		a := append([]string{"backup", "restore", "resume-local", "--kingresd", "k"}, args...)
		if code, _, _ := e.run(a...); code == 0 || len(*ran) != 1 {
			t.Fatalf("%s: kingresd was run", name)
		}
	}
}
