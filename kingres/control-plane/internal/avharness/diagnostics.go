// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SampleEvent is a record of the harness itself, not of a client or a fault: the set of prepared transactions
// (pg_prepared_xacts) that one node showed changed. Via is the node, Note the gids. The checker ignores it.
const SampleEvent = "sample"

// sampleEvery is how often the prepared transactions of each node are looked at.
const sampleEvery = 50 * time.Millisecond

// SamplePrepared records, until ctx ends, every change of the prepared transactions of every node into rec. A node
// that does not answer (paused, killed) is skipped for that round; the sampler never blocks the run.
func (c *Cluster) SamplePrepared(ctx context.Context, rec *Recorder) *sync.WaitGroup {
	var wg sync.WaitGroup
	for i := range c.Nodes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			last := "\x00"
			for ctx.Err() == nil {
				pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				conn, err := c.Store.connect(pctx, i)
				if err == nil {
					for ctx.Err() == nil && pctx.Err() == nil {
						rows, qerr := conn.Query(pctx, "SELECT gid FROM pg_prepared_xacts ORDER BY gid")
						if qerr != nil {
							break
						}
						var gids []string
						for rows.Next() {
							var g string
							if rows.Scan(&g) == nil {
								gids = append(gids, g)
							}
						}
						rows.Close()
						now := strings.Join(gids, ",")
						if len(now) > 400 {
							now = now[:400] + "..."
						}
						if now != last {
							last = now
							rec.Add(Event{Process: -3, Type: SampleEvent, F: "prepared", Via: i, Note: fmt.Sprintf("%d: %s", len(gids), now)})
						}
						time.Sleep(sampleEvery)
					}
					_ = conn.Close(context.Background())
				}
				cancel()
				sleepCtx2(ctx, sampleEvery)
			}
		}(i)
	}
	return &wg
}

// explainStale lists, for the first few findings that say a read missed an acknowledged effect (RESURRECTED_ROWS,
// STALE_READ), what the history knew around them: when the acknowledgement came, which node answered the read, and the
// prepared transactions every node showed in the seconds around it.
func explainStale(w io.Writer, events []Event, rep *Report) {
	shown := 0
	for _, a := range rep.Violations {
		if a.Kind != KResurrected && a.Kind != KStale {
			continue
		}
		if shown++; shown > 3 {
			break
		}
		var read *Event
		for i := range events {
			if events[i].Index == a.Read {
				read = &events[i]
				break
			}
		}
		if read == nil {
			continue
		}
		lo, hi := read.TimeNS-3*int64(time.Second), read.TimeNS+500*int64(time.Millisecond)
		fmt.Fprintf(w, "context of %s, read %d at +%.3f s via node %d (%s), transaction %d:\n", a.Kind, read.Index, float64(read.TimeNS)/1e9, read.Via, read.Shape, a.Tx)
		for _, e := range events {
			switch {
			case e.Type == SampleEvent && e.TimeNS >= lo && e.TimeNS <= hi:
				fmt.Fprintf(w, "  +%.3f s node %d prepared %s\n", float64(e.TimeNS)/1e9, e.Via, e.Note)
			case e.Type == NemesisEvent && e.TimeNS >= lo-30*int64(time.Second) && e.TimeNS <= hi:
				fmt.Fprintf(w, "  +%.3f s nemesis %s %s\n", float64(e.TimeNS)/1e9, e.F, e.Note)
			case e.F == FRetire && e.Tx == a.Tx:
				fmt.Fprintf(w, "  +%.3f s retire %s of transaction %d, process %d via node %d %s\n", float64(e.TimeNS)/1e9, e.Type, e.Tx, e.Process, e.Via, e.Err)
			}
		}
	}
}

// SaveLogs copies the logs of every node (kingresd and the instances, at most 32 MiB of the end of each file) into
// dir/name, for a run that failed, so that a failure can be read after the cluster is gone.
func (c *Cluster) SaveLogs(dir, name string) string {
	out := filepath.Join(dir, name+"-logs")
	for _, n := range c.Nodes {
		dst := filepath.Join(out, fmt.Sprintf("node%d", n.Index))
		_ = os.MkdirAll(dst, 0o755)
		copyTail(n.LogFile, filepath.Join(dst, "kingresd.log"))
		var files []string
		_ = filepath.Walk(n.DataDir, func(p string, fi os.FileInfo, err error) error {
			if err == nil && !fi.IsDir() && strings.HasSuffix(p, ".log") && !strings.Contains(p, string(filepath.Separator)+"base"+string(filepath.Separator)) {
				files = append(files, p)
			}
			return nil
		})
		sort.Strings(files)
		for _, p := range files {
			rel, _ := filepath.Rel(n.DataDir, p)
			copyTail(p, filepath.Join(dst, strings.ReplaceAll(rel, string(filepath.Separator), "_")))
		}
	}
	return out
}

func copyTail(src, dst string) {
	f, err := os.Open(src)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err == nil && fi.Size() > 32<<20 {
		_, _ = f.Seek(fi.Size()-(32<<20), io.SeekStart)
	}
	o, err := os.Create(dst)
	if err != nil {
		return
	}
	defer func() { _ = o.Close() }()
	_, _ = io.Copy(o, f)
}

// classicViolation says whether the report holds a violation other than a fracture (which depends on the build).
func classicViolation(rep *Report) bool {
	for _, a := range rep.Violations {
		if a.Kind != KFractured {
			return true
		}
	}
	return false
}
