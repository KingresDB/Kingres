// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The systems of the workload smoke (design 17.4): S1b a plain instance with
// none of the KingresDB extensions preloaded, S3 one KingresDB server, S4 the
// product's own three servers. They run one after the other, never together
// (design 5.3 rule 5).
var smokeSystems = []string{"s1b", "s3", "s4"}

// SmokeConfig tells World where the scripts are.
type SmokeConfig struct {
	BenchDir string // kingres/bench
	Seconds  int    // per workload (30)
	Run      Runner // ExecRunner when nil
}

// SmokeSystems forms each system in turn, runs rig/systems.sh against it
// (W1, W2a and W6; W4 has no script in this build, and systems.sh says so and
// writes not-built.txt) and stops it before the next. Output goes to out. The
// World must have its Smoke field set.
func (w *World) SmokeSystems(ctx context.Context, spec chaos.WorldSpec, out io.Writer) error {
	if w.Smoke.BenchDir == "" {
		return fmt.Errorf("the smoke needs the bench directory (World.Smoke.BenchDir)")
	}
	sec := w.Smoke.Seconds
	if sec <= 0 {
		sec = 30
	}
	run := w.Smoke.Run
	if run == nil {
		run = ExecRunner
	}
	for _, sys := range smokeSystems {
		if err := w.smokeOne(ctx, sys, spec, sec, run, out); err != nil {
			return fmt.Errorf("%s: %w", sys, err)
		}
	}
	return nil
}

// smokeCommand is the command line of rig/systems.sh: the scripts call psql and pgbench of the installation of the major, which is not on the
// PATH of the launcher (PATH=/usr/local/bin:/usr/bin:/bin), so the PATH of the script starts with its bin directory. stats are the connection
// strings of every server of the system (S4 has three, each with its own service password): the rows-affected check of the workloads sums the
// counters of all of them (KINGRES_BENCH_STAT_CONNSTRS, one per line).
func smokeCommand(script, pgbin, pathEnv string, stats []string, sys, connstr, root, dir string, sec int) []string {
	args := []string{"bash", script, "--system", sys, "--connstr", connstr, "--root", root, "--out", dir, "--seconds", strconv.Itoa(sec)}
	var pre []string
	if pgbin != "" {
		pre = append(pre, "PATH="+pgbin+":"+pathEnv)
	}
	if len(stats) > 1 {
		pre = append(pre, "KINGRES_BENCH_STAT_CONNSTRS="+strings.Join(stats, "\n"))
	}
	if len(pre) == 0 {
		return args
	}
	return append(append([]string{"env"}, pre...), args...)
}

func (w *World) smokeOne(ctx context.Context, sys string, spec chaos.WorldSpec, sec int, run Runner, out io.Writer) error {
	t := newTB("smoke-"+sys, func(s string) { w.logf("smoke %s: %s", sys, s) })
	defer t.runCleanups()
	var connstr string
	var stats []string
	if err := guard(func() { connstr, stats = formSystem(t, sys) }); err != nil {
		return fmt.Errorf("forming the system: %w", err)
	}
	root := filepath.ToSlash(spec.Root)
	dir := path.Join(root, "smoke")
	if err := os.MkdirAll(filepath.FromSlash(dir), 0o700); err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, time.Duration(sec*3*3+600)*time.Second)
	defer cancel()
	cmd := smokeCommand(path.Join(filepath.ToSlash(w.Smoke.BenchDir), "rig/systems.sh"), os.Getenv("KINGRES_PG_BIN"), os.Getenv("PATH"), stats, sys, connstr, root, dir, sec)
	o, code, err := run(rctx, cmd[0], cmd[1:]...)
	fmt.Fprint(out, o)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("rig/systems.sh exited %d", code)
	}
	return nil
}

// formSystem forms one system and returns its connection string and, for a system of several servers, the connection string of each; a failure
// stops the goroutine through the TB.
func formSystem(t *tb, sys string) (string, []string) {
	switch sys {
	case "s1b":
		in := pgtest.Start(t, nil)
		return in.DSN("postgres"), nil
	case "s3", "s4":
		n := 1
		if sys == "s4" {
			n = 3
		}
		c := clustertest.Form(t, n)
		leader := c.Leader()
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "smoke", "sharding": map[string]any{"enabled": true, "bucketCount": 24}, "replication": map[string]any{}})
		leader.WaitTaskDone(clustertest.TaskID(body), 5*time.Minute)
		dsnOf := func(nd *clustertest.Node) string {
			pw, err := os.ReadFile(filepath.Join(nd.DataDir, "service-credentials"))
			if err != nil {
				t.Fatalf("service credentials: %v", err)
			}
			dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: "127.0.0.1"}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(nd.PGPort)},
				pgconninfo.Pair{Key: "dbname", Value: "smoke"}, pgconninfo.Pair{Key: "user", Value: "kingresd"}, pgconninfo.Pair{Key: "password", Value: strings.TrimSpace(string(pw))},
				pgconninfo.Pair{Key: "sslmode", Value: "disable"})
			if err != nil {
				t.Fatalf("%v", err)
			}
			return dsn
		}
		var all []string
		for _, nd := range c.Nodes {
			all = append(all, dsnOf(nd))
		}
		return dsnOf(leader), all
	}
	t.Fatalf("unknown system %q", sys)
	return "", nil
}
