// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// stepOf finds a step of a result by the start of its name.
func stepOf(res engine.VerifyResult, prefix string) *engine.VerifyStep {
	for i := range res.Steps {
		if strings.HasPrefix(res.Steps[i].Name, prefix) {
			return &res.Steps[i]
		}
	}
	return nil
}

// Design 12 on one server: level 1 reads the repository, level 2 restores into a scratch directory, recovers to the end of the backup and runs a session in every
// database, level 3 adds pg_verifybackup of the combined directory; a damaged object, a missing segment and an archive with a hole each fail the right step, and a
// scratch instance never promotes and never stays.
func TestVerificationOfABackupOnOneServer(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	c := r.conn()
	for _, q := range []string{`CREATE TABLE t (id int PRIMARY KEY, v text)`, `INSERT INTO t SELECT g, repeat('x', 50) FROM generate_series(1, 20000) g`, `CHECKPOINT`} {
		if _, err := c.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	full, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Full, r.opts())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `INSERT INTO t SELECT g, repeat('y', 50) FROM generate_series(20001, 40000) g`); err != nil {
		t.Fatal(err)
	}
	inc, err := r.eng.Backup(ctx, r.inst, r.lin, engine.Incremental, r.opts())
	if err != nil {
		t.Fatal(err)
	}
	// more WAL after the backup, switched and archived, so that there is something after its end
	if _, err := c.Exec(ctx, `INSERT INTO t SELECT g, 'z' FROM generate_series(40001, 41000) g`); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(ctx, `SELECT pg_switch_wal()`); err != nil {
		t.Fatal(err)
	}

	t.Run("level 1 reads the repository", func(t *testing.T) {
		res, err := r.eng.Verify(ctx, r.lin, inc, engine.VerifyRepository)
		if err != nil || !res.OK || res.Failure != "" {
			t.Fatalf("%+v %v", res, err)
		}
		for _, n := range []string{"chain", "objects of " + full.Label, "objects of " + inc.Label, "WAL of " + inc.Label, "archive after " + inc.Label} {
			if s := stepOf(res, n); s == nil || !s.OK {
				t.Errorf("step %q: %+v", n, s)
			}
		}
		if stepOf(res, "restore") != nil || !strings.Contains(res.Proves, "does not prove that PostgreSQL can read the data") {
			t.Fatalf("a repository check ran a restore or claims too much: %+v", res)
		}
	})

	t.Run("level 3 restores, recovers and runs a session", func(t *testing.T) {
		res, err := r.eng.Verify(ctx, r.lin, inc, engine.VerifyCombined)
		if err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
		if s := stepOf(res, "restore into a scratch directory"); s == nil || !strings.Contains(s.Detail, "pg_verifybackup") {
			t.Fatalf("%+v", res.Steps)
		}
		if s := stepOf(res, "start and recover"); s == nil || !s.OK || !strings.Contains(s.Detail, "not promoted") {
			t.Fatalf("%+v", res.Steps)
		}
		if s := stepOf(res, "a session in every database"); s == nil || !s.OK || !strings.Contains(s.Detail, "postgres") {
			t.Fatalf("%+v", res.Steps)
		}
		// the scratch is gone: no directory and no postmaster left
		if ents, _ := os.ReadDir(filepath.Join(r.in.Root, "sc")); len(ents) != 0 {
			t.Fatalf("the scratch root is not empty: %v", ents)
		}
	})

	t.Run("level 2 is the restore without the check of the combined directory", func(t *testing.T) {
		res, err := r.eng.Verify(ctx, r.lin, full, engine.VerifyRestore)
		if err != nil || !res.OK {
			t.Fatalf("%+v %v", res, err)
		}
		if s := stepOf(res, "restore into a scratch directory"); s == nil || strings.Contains(s.Detail, "pg_verifybackup") {
			t.Fatalf("%+v", res.Steps)
		}
	})

	st, _ := r.eng.Store(r.lin.Repository)
	t.Run("a damaged object fails level 1 and names it", func(t *testing.T) {
		rec, _ := r.eng.List(ctx, r.lin)
		var label string
		for _, x := range rec {
			if x.Label == inc.Label {
				label = x.Label
			}
		}
		objs, _ := st.List(ctx, repo.BackupPrefix(r.lin.Ref(), label)+repo.BackupDataDir)
		var victim string
		for _, o := range objs {
			if strings.HasSuffix(o.Key, "/backup_label") {
				victim = o.Key
			}
		}
		if victim == "" {
			t.Fatal("no backup_label")
		}
		p := filepath.Join(r.repoDir, filepath.FromSlash(victim))
		orig, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		bad := append([]byte(nil), orig...)
		bad[0] ^= 0xff
		if err := os.WriteFile(p, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := r.eng.Verify(ctx, r.lin, inc, engine.VerifyRestore)
		if err != nil || res.OK || !strings.Contains(res.Failure, "objects of "+inc.Label) || !strings.Contains(res.Failure, "backup_label") {
			t.Fatalf("%+v %v", res, err)
		}
		if stepOf(res, "restore") != nil {
			t.Fatal("a failed repository check went on to restore")
		}
		if err := os.WriteFile(p, orig, 0o600); err != nil {
			t.Fatal(err)
		}
		if res, _ := r.eng.Verify(ctx, r.lin, inc, engine.VerifyRepository); !res.OK {
			t.Fatalf("the restored object still fails: %+v", res)
		}
	})

	t.Run("a hole in the archive after the backup fails the archive step", func(t *testing.T) {
		// three more segments after the end of the backup, so that one in the middle can be taken away
		for i := 0; i < 3; i++ {
			if _, err := c.Exec(ctx, `INSERT INTO t SELECT g, 'w' FROM generate_series(50001, 50100) g ON CONFLICT DO NOTHING`); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Exec(ctx, `SELECT pg_switch_wal()`); err != nil {
				t.Fatal(err)
			}
		}
		var tls []repo.TimelineState
		for i := 0; i < 120; i++ {
			tls, _ = repo.InspectArchive(ctx, st, r.lin.Ref(), 16<<20)
			if len(tls) > 0 && tls[len(tls)-1].Count >= 7 {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		recs, _ := r.eng.List(ctx, r.lin)
		head := recs[len(recs)-1]
		endNo := mustLSN(t, head.EndLSN) / (16 << 20)
		last := tls[len(tls)-1]
		mid := repo.SegmentName(head.Timeline, (endNo+2)*(16<<20), 16<<20)
		if mid >= last.Last || mid <= repo.SegmentName(head.Timeline, endNo*(16<<20), 16<<20) {
			t.Fatalf("no segment in the middle: end %d, %+v", endNo, last)
		}
		var removed []string
		for _, ext := range repo.WALSuffixes {
			w, _ := repo.ParseWALName(mid)
			k := repo.ArchiveKey(r.lin.Ref(), w, ext)
			p := filepath.Join(r.repoDir, filepath.FromSlash(k))
			if os.Remove(p) == nil {
				_ = os.Remove(p + repo.MetaSuffix)
				removed = append(removed, k)
			}
		}
		if len(removed) != 1 {
			t.Fatalf("the segment %s was not found in the repository: %v", mid, removed)
		}
		res, err := r.eng.Verify(ctx, r.lin, inc, engine.VerifyRepository)
		if err != nil || res.OK || !strings.Contains(res.Failure, "archive after") || !strings.Contains(res.Failure, mid) {
			t.Fatalf("%+v %v", res, err)
		}
	})
}

func mustLSN(t *testing.T, s string) uint64 {
	t.Helper()
	v, err := repo.ParseLSN(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
