// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// refusals are the lines of the PostgreSQL logs of every instance of every server that say that the access rules refused a login to the database.
func refusals(t *testing.T, f *incomingFixture, db string) []string {
	t.Helper()
	var out []string
	for _, n := range f.c.Nodes {
		logs, err := filepath.Glob(filepath.Join(n.DataDir, "instances", "*", "pgdata", "log", "*"))
		if err != nil {
			t.Fatal(err)
		}
		started, err := filepath.Glob(filepath.Join(n.DataDir, "instances", "*", "pgdata", "kingres-startup.log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range append(logs, started...) {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(string(b), "\n") {
				if strings.Contains(line, "rejects connection") && strings.Contains(line, db) {
					out = append(out, line)
				}
			}
		}
	}
	return out
}

// TestLiveTransferIncomingAFailingStreamDoesNotFillTheLog: a stream that keeps failing (here the slot on the source is gone) starts a pass every few seconds,
// and every pass asks for the proof that the private database is shut. The proof is a login that pg_hba.conf refuses, so every instance of every server writes a
// line. It is made again only when the instance or its rules changed, not on every pass, and the lines name the check and not the requesting role.
func TestLiveTransferIncomingAFailingStreamDoesNotFillTheLog(t *testing.T) {
	ctx := context.Background()
	f := newIncomingFixture(t)
	id := f.start()
	f.wait(id, 8*time.Minute, "streaming")
	priv := privateNameOf(t, f.c, id)

	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/pause", id), nil)
	f.wait(id, time.Minute, "paused")
	until(t, time.Minute, "the slot to be dropped", func() bool {
		_, err := f.sc.Exec(ctx, "SELECT pg_drop_replication_slot(slot_name) FROM pg_replication_slots WHERE slot_name LIKE 'kingres_xfer_%'")
		return err == nil
	})
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/resume", id), nil)
	until(t, 2*time.Minute, "the stream to fail", func() bool {
		return f.leader.Expect(200, "GET", fmt.Sprintf("/live-transfers/%d", id), nil)["stateDetail"] == "stream_interrupted"
	})
	before := len(refusals(t, f, priv))
	time.Sleep(time.Minute) // about a dozen passes
	all := refusals(t, f, priv)
	// Nothing changes in this minute, so at most one round of proofs falls into it.
	instances := 0
	for _, n := range f.c.Nodes {
		dirs, _ := filepath.Glob(filepath.Join(n.DataDir, "instances", "*", "pgdata"))
		instances += len(dirs)
	}
	if got := len(all) - before; got > instances {
		t.Errorf("%d refused logins in a minute of a failing stream, with %d instances", got, instances)
	}
	if len(all) == 0 {
		t.Error("no instance was ever asked for the proof")
	}
	for _, line := range all {
		if !strings.Contains(line, `user "kingres_shut_check"`) {
			t.Fatalf("a refused login that is not the check: %s", line)
		}
	}
	noLogin(t, f, priv, "while the stream fails")
	f.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/abandon", id), map[string]any{})
	f.wait(id, 3*time.Minute, "abandoned")
}
