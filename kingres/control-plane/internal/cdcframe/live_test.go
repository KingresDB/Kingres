// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcframe

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
)

// pipeConn is a runner process on pipes.
type pipeConn struct {
	io.Reader
	io.WriteCloser
	cmd *exec.Cmd
}

func (p *pipeConn) Close() error {
	_ = p.WriteCloser.Close()
	_ = p.cmd.Process.Kill()
	return p.cmd.Wait()
}

// TestLiveLargeTransactionThroughTheSpool is the trial against a real runner and a real source (run by hand, see the notes of agent p25run4): it starts the
// runner with the start file, runs a shell command that makes ONE transaction of ROWS rows, and checks that the transaction arrives through the disk spool
// (memory bound 256 KiB) with all its events, and that the file is gone after Ack.
//
//	KINGRES_CDC_LIVE_JAVA=java KINGRES_CDC_LIVE_CP=... KINGRES_CDC_LIVE_START=start.json KINGRES_CDC_LIVE_DML='bash dml.sh' KINGRES_CDC_LIVE_ROWS=400000
func TestLiveLargeTransactionThroughTheSpool(t *testing.T) {
	java := os.Getenv("KINGRES_CDC_LIVE_JAVA")
	if java == "" {
		t.Skip("KINGRES_CDC_LIVE_JAVA is not set")
	}
	rows, _ := strconv.Atoi(os.Getenv("KINGRES_CDC_LIVE_ROWS"))
	raw, err := os.ReadFile(os.Getenv("KINGRES_CDC_LIVE_START"))
	if err != nil {
		t.Fatal(err)
	}
	var sf struct {
		Kind       string         `json:"kind"`
		MirrorID   string         `json:"mirrorId"`
		Properties map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(raw, &sf); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(java, "-Duser.timezone=UTC", "-Dkingres.cdc.state="+t.TempDir(), "-Xmx512m", "-cp", os.Getenv("KINGRES_CDC_LIVE_CP"), "org.kingres.cdc.runner.Runner")
	cmd.Env = append(os.Environ(), "KINGRES_CDC_TEST_PLAINTEXT=1")
	cmd.Stderr = os.Stderr
	in, _ := cmd.StdinPipe()
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	start := NewStart(cce.Kind(sf.Kind), sf.MirrorID, nil, sf.Properties)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	c, err := Open(ctx, &pipeConn{out, in, cmd}, Options{Start: &start, SpoolDir: dir, SpoolMemBytes: 256 << 10, SpoolQuota: 4 << 30})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := c.Hello()
	t.Logf("hello: kind=%s sourceVersion=%q sourceId=%q caps=%v", h.Kind, h.SourceVersion, h.SourceID, h.Capabilities)
	if h.SourceVersion == "" || h.SourceID == "" {
		t.Errorf("the hello lacks sourceVersion or sourceId: %+v", h)
	}
	if dml := os.Getenv("KINGRES_CDC_LIVE_DML"); dml != "" {
		go func() {
			time.Sleep(5 * time.Second)
			if out, err := exec.Command("bash", "-c", dml).CombinedOutput(); err != nil {
				t.Errorf("dml: %v %s", err, out)
			}
		}()
	}
	maxFiles := 0
	for {
		it, err := c.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ents, _ := os.ReadDir(dir); len(ents) > maxFiles {
			maxFiles = len(ents)
		}
		tx, ok := it.(*cce.Txn)
		if !ok || tx.EventCount() < rows/2 {
			if hb, ok := it.(*cce.Heartbeat); ok {
				_ = c.Ack(ctx, hb.Seq)
			}
			continue
		}
		t.Logf("transaction %s: %d events, spooled=%v held=%d bytes", tx.ID, tx.EventCount(), tx.Spooled != nil, c.Held())
		if tx.Spooled == nil {
			t.Fatal("a transaction of this size must be spooled")
		}
		ids := map[string]bool{}
		n := 0
		err = tx.EachEvent(func(e *cce.Event) error {
			n++
			ids[string(e.After[0].S)] = true
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n != rows || len(ids) != rows {
			t.Fatalf("read back %d events, %d distinct ids, want %d", n, len(ids), rows)
		}
		if err := c.Ack(ctx, tx.Seq); err != nil {
			t.Fatal(err)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Fatalf("%d files left after Ack", len(ents))
		}
		t.Logf("ok: %d events through the spool, max %d file(s) at once", n, maxFiles)
		return
	}
}
