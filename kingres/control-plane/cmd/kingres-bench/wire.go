// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/bench"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos/avworld"
)

// wireCluster plugs the cluster glue (design 22, item G1) into the real forms
// of chaos-run, selftest and selftest -trial. It runs from main, not from an
// init function, so that the tests of the commands keep the unwired state.
func wireCluster() {
	worldFor = func(major int, root string, getenv func(string) string) (chaos.World, error) {
		if err := selectMajor(major, getenv); err != nil {
			return nil, err
		}
		return &avworld.World{
			Log:   func(s string) { fmt.Fprintln(os.Stderr, s) },
			Smoke: avworld.SmokeConfig{BenchDir: benchDir(getenv), Seconds: 30},
		}, nil
	}
	trialFor = func(root string) (bench.TrialMachine, error) {
		cfg := avworld.MachineConfig{Root: root, BenchDir: benchDir(os.Getenv)}
		if v := os.Getenv("KINGRES_BENCH_BUDGET_BYTES"); v != "" {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n <= 0 || n > bench.BudgetBytes {
				return nil, fmt.Errorf("KINGRES_BENCH_BUDGET_BYTES %q is not a size from 1 to %d", v, bench.BudgetBytes)
			}
			cfg.BudgetBytes = n
		}
		if os.Geteuid() != 0 {
			cfg.Elevate = []string{"sudo", "-n"}
		}
		return avworld.NewMachine(cfg), nil
	}
}

// selectMajor points the cluster code at the installation of the major:
// KINGRES_PG18 or KINGRES_PG19 (as dev/ext-majors.sh reads them) is the
// installation prefix, KINGRES_PG_BIN its bin directory; KINGRESD_BIN is the
// product's server binary and has no default.
func selectMajor(major int, getenv func(string) string) error {
	if getenv("KINGRESD_BIN") == "" {
		return errors.New("KINGRESD_BIN is not set: the product's server binary is needed to form a cluster")
	}
	if prefix := getenv("KINGRES_PG" + strconv.Itoa(major)); prefix != "" {
		if err := os.Setenv("KINGRES_PG_BIN", filepath.Join(prefix, "bin")); err != nil {
			return err
		}
	} else if getenv("KINGRES_PG_BIN") == "" {
		return fmt.Errorf("KINGRES_PG%d (the installation of PostgreSQL %d) is not set", major, major)
	}
	if err := os.Setenv("KINGRESD_BIN", getenv("KINGRESD_BIN")); err != nil {
		return err
	}
	return nil
}

// benchDir is kingres/bench: KINGRES_BENCH_DIR, or the working directory
// when the campaign was started from there.
func benchDir(getenv func(string) string) string {
	if d := getenv("KINGRES_BENCH_DIR"); d != "" {
		return d
	}
	wd, _ := os.Getwd()
	return wd
}
