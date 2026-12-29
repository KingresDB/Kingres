// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/lease"
)

func TestSplitTakeEpoch(t *testing.T) {
	rest, r, err := splitTakeEpoch([]string{"-data-dir", "d", "-take-epoch", "-group", "3", "-accept-data-loss"})
	if err != nil || !r.requested || r.group != 3 || !slices.Equal(rest, []string{"-data-dir", "d"}) {
		t.Fatalf("%v %+v %v", rest, r, err)
	}
	// Without the command the words are left for the others: -accept-data-loss also belongs to -release-map-hold.
	in := []string{"-release-map-hold", "-lost", "s2", "-accept-data-loss"}
	if rest, r, err := splitTakeEpoch(in); err != nil || r.requested || !slices.Equal(rest, in) {
		t.Fatalf("%v %+v %v", rest, r, err)
	}
	for _, bad := range [][]string{{"-take-epoch"}, {"-take-epoch", "-group", "1"}, {"-take-epoch", "-accept-data-loss"}, {"-take-epoch", "-group=-1", "-accept-data-loss"}} {
		if _, _, err := splitTakeEpoch(bad); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
}

func TestTakeGroupEpoch(t *testing.T) {
	setup := func(t *testing.T, role string) config.Config {
		dir := t.TempDir()
		for _, d := range []string{leaseDirName, filepath.Join("instances", "1")} {
			if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "instances", "1", "kingres-role.json"), []byte(role), 0o600); err != nil {
			t.Fatal(err)
		}
		var cfg config.Config
		cfg.DataDir, cfg.AuditFile = dir, filepath.Join(dir, "audit.jsonl")
		cfg.HA.LeaseDuration, cfg.HA.LeaseMargin = 2*time.Second, 500*time.Millisecond
		return cfg
	}
	const primary = `{"group":1,"role":"primary","origin":"own","term":1,"epoch":1}`
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	env := func(down ...string) takeEpochEnv {
		return takeEpochEnv{
			members: func() ([]string, error) { return []string{"a", "b", "c"}, nil },
			holds:   func(context.Context, string, int32) (bool, error) { return false, nil },
			ask: func(_ context.Context, s string, req lease.Request) (lease.Reply, error) {
				if !req.DryRun || req.Group != 1 {
					return lease.Reply{}, errors.New("the command must only ask")
				}
				if slices.Contains(down, s) {
					return lease.Reply{}, errors.New("down")
				}
				return lease.Reply{Granted: true, Epoch: 4, Owner: "b"}, nil
			},
		}
	}
	args := takeEpochArgs{requested: true, group: 1, accept: true}
	claim := func(cfg config.Config) string {
		b, _ := os.ReadFile(lease.MarkerPath(filepath.Join(cfg.DataDir, leaseDirName), lease.ClaimMarker, 1))
		return strings.TrimSpace(string(b))
	}

	cfg := setup(t, primary)
	rules := quiescedPrimary(t, cfg.DataDir, 1)
	if err := takeGroupEpochWith(cfg, "a", args, env("b"), log, io.Discard); err != nil {
		t.Fatal(err)
	}
	rules()
	if got := claim(cfg); !strings.HasPrefix(got, "4 0 true false ") {
		t.Fatalf("claim %q", got)
	}
	if audit := auditText(cfg.DataDir); !strings.Contains(audit, `"action":"takeGroupEpoch"`) || !strings.Contains(audit, `"highestEpoch":4`) {
		t.Fatalf("audit %s", audit)
	}

	// The recorded owner answers as the holder: refused without the second confirmation, and with it the claim says so.
	running := env()
	running.holds = func(_ context.Context, s string, _ int32) (bool, error) { return s == "b", nil }
	cfg = setup(t, primary)
	if err := takeGroupEpochWith(cfg, "a", args, running, log, io.Discard); err == nil || claim(cfg) != "" {
		t.Fatalf("a claim over a running primary: %v %q", err, claim(cfg))
	}
	held := env()
	held.ask = func(context.Context, string, lease.Request) (lease.Reply, error) {
		return lease.Reply{Holder: "b", Epoch: 4, Owner: "b"}, nil
	}
	if err := takeGroupEpochWith(cfg, "a", args, held, log, io.Discard); err == nil || claim(cfg) != "" {
		t.Fatalf("a claim while the grantors hold the lease for the owner: %v %q", err, claim(cfg))
	}
	over := args
	over.overrule = true
	marker := lease.MarkerPath(filepath.Join(cfg.DataDir, leaseDirName), lease.RelinquishedMarker, 1)
	if err := os.WriteFile(marker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := takeGroupEpochWith(cfg, "a", over, running, log, io.Discard); err != nil || !strings.HasPrefix(claim(cfg), "4 0 true true ") {
		t.Fatalf("overruled: %v %q", err, claim(cfg))
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the relinquished marker is still there")
	}

	cfg = setup(t, primary)
	if err := takeGroupEpochWith(cfg, "a", args, env("b", "c"), log, io.Discard); err == nil || claim(cfg) != "" {
		t.Fatalf("a claim without a majority: %v %q", err, claim(cfg))
	}
	cfg = setup(t, `{"group":1,"role":"standby","origin":"copy","term":1}`)
	if err := takeGroupEpochWith(cfg, "a", args, env(), log, io.Discard); err == nil || claim(cfg) != "" {
		t.Fatalf("a claim on a standby: %v %q", err, claim(cfg))
	}
}
