// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ledgernotary

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Review L3: the child gets a minimal environment, dies with kingresd, and is not started over a home directory others can enter.
func TestSupervisedProcessHasAMinimalEnvironmentAndATiedLife(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	script := filepath.Join(dir, "kingres-notary")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nenv > "+envFile+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KINGRES_SECRET_TOKEN", "must-not-reach-the-validator")
	s, err := NewSupervisor(SupervisorConfig{Binary: script, Home: home, API: "http://127.0.0.1:26658", Min: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "the environment file", func() bool { _, err := os.Stat(envFile); return err == nil })
	waitFor(t, "the process", func() bool { return s.Status().Running })
	time.Sleep(100 * time.Millisecond)
	b, _ := os.ReadFile(envFile)
	got := strings.Fields(string(b))
	for _, kv := range got {
		if strings.HasPrefix(kv, "KINGRES_") || strings.Contains(kv, "must-not-reach") {
			t.Errorf("the validator got %s", kv)
		}
	}
	if !strings.Contains(string(b), "PATH=") {
		t.Errorf("no PATH: %q", b)
	}
	s.Stop()
	// the child is tied to the parent
	cmd := exec.Command("true")
	confine(cmd)
	if cmd.SysProcAttr == nil || cmd.SysProcAttr.Pdeathsig != syscall.SIGTERM {
		t.Fatalf("%+v", cmd.SysProcAttr)
	}
}

func TestSupervisorRefusesAHomeThatOthersCanEnter(t *testing.T) {
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	script := filepath.Join(dir, "kingres-notary")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+started+"\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o755); err != nil {
		t.Fatal(err)
	}
	s, _ := NewSupervisor(SupervisorConfig{Binary: script, Home: home, API: "http://127.0.0.1:26658", Min: 10 * time.Millisecond, Max: 20 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.Start(ctx)
	waitFor(t, "the refusal", func() bool { return strings.Contains(s.Status().LastExit, "0755") })
	if _, err := os.Stat(started); err == nil {
		t.Fatal("a validator was started over a home that others can enter")
	}
	s.Stop()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatal(err)
	}
	s.Start(ctx)
	waitFor(t, "the start after chmod", func() bool { _, err := os.Stat(started); return err == nil })
	s.Stop()
}
