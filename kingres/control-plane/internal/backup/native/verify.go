// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
)

// What a pass of each level proves, in the words of the report (design 12): nothing is claimed that was not run.
const (
	provesRepository = "Every stored object of the chain has the digest and the size that were recorded when it was written, the chain is complete, and the WAL the backup needs and the WAL after it are in the archive. It does not prove that PostgreSQL can read the data."
	provesRestore    = "The repository checks, and the backup restores to its own end: the files were combined, the instance recovered from the archive to the end of the backup and answered a session in every database. WAL beyond that point is checked for presence only."
	provesCombined   = "The restore checks, and the combined directory passes pg_verifybackup before the instance starts. It does not prove more about the stored files than the digests of the first level."
)

// Verify implements engine.Engine (design 12), on this server and without a cluster: level 1 reads the repository, level 2 restores into a scratch directory, recovers
// to the end of the backup and runs a session in every database, level 3 also checks the combined directory with pg_verifybackup. A failed check is the result, not an
// error; the error is for a verification that could not be run (a cancelled context, a program that is missing). The scratch instance never promotes and is removed.
func (e *Engine) Verify(ctx context.Context, lin engine.Lineage, ref engine.BackupRef, level engine.VerifyLevel) (res engine.VerifyResult, rerr error) {
	res = engine.VerifyResult{Level: level, OK: true, Proves: provesRepository}
	lim := engine.LimitsOf(ctx)
	if level < engine.VerifyRepository || level > engine.VerifyCombined {
		return res, fmt.Errorf("verification level %d is not known", level)
	}
	step := func(name string, f func() (string, error)) bool {
		start := time.Now()
		detail, err := f()
		s := engine.VerifyStep{Name: name, OK: err == nil, Millis: time.Since(start).Milliseconds(), Detail: detail}
		if err != nil {
			s.Detail = err.Error()
			res.OK, res.Failure = false, name+": "+err.Error()
		}
		res.Steps = append(res.Steps, s)
		return err == nil
	}
	st, err := e.Store(lin.Repository)
	if err != nil {
		return res, err
	}
	var recs []repo.BackupRecord
	if !step("chain", func() (string, error) {
		var err error
		recs, err = chain(ctx, st, lin.Ref(), ref.Label)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%d backup(s), from %s to %s", len(recs), recs[0].Label, ref.Label), nil
	}) {
		return res, ctx.Err()
	}
	for _, rec := range recs {
		rec := rec
		if !step("objects of "+rec.Label, func() (string, error) { return verifyObjects(ctx, st, lin.Ref(), rec) }) {
			return res, ctx.Err()
		}
		if !step("WAL of "+rec.Label, func() (string, error) { return verifyBackupWAL(ctx, st, lin.Ref(), rec) }) {
			return res, ctx.Err()
		}
	}
	head := recs[len(recs)-1]
	if !step("archive after "+head.Label, func() (string, error) { return verifyArchiveAfter(ctx, st, lin.Ref(), head) }) {
		return res, ctx.Err()
	}
	if level == engine.VerifyRepository {
		return res, ctx.Err()
	}
	res.Proves = provesRestore
	if level == engine.VerifyCombined {
		res.Proves = provesCombined
	}
	if e.opts.BinDir == "" || e.opts.DataDir == "" {
		return res, errors.New("verification at level 2 needs the PostgreSQL programs and the data directory of kingresd")
	}
	if lim.MaxBytes > 0 {
		// verification.maxGigabytes: a restore into a scratch place is limited in size (design 12); the largest backup of the chain is what the scratch directory holds
		if !step("size limit", func() (string, error) {
			var biggest int64
			for _, rec := range recs {
				if rec.SizeBytes > biggest {
					biggest = rec.SizeBytes
				}
			}
			if biggest > lim.MaxBytes {
				return "", fmt.Errorf("the backup is %d bytes and verification.maxGigabytes allows %d: nothing was restored (verify at the level of the repository, or raise the setting)", biggest, lim.MaxBytes)
			}
			return fmt.Sprintf("%d bytes, within the limit of %d", biggest, lim.MaxBytes), nil
		}) {
			return res, ctx.Err()
		}
	}
	scratchDir, err := os.MkdirTemp(e.scratchRoot(), "v-")
	if err != nil {
		return res, err
	}
	dir := filepath.Join(scratchDir, "pgdata")
	defer func() {
		// restore.keepScratchOnFailure: the directory of a failed verification stays for the inspection, and the failure says where it is
		if !res.OK && lim.KeepScratchOnFailure {
			res.Failure += " (the scratch directory is kept at " + scratchDir + ")"
			return
		}
		_ = os.RemoveAll(scratchDir)
	}()
	var sc *Scratch
	defer func() {
		if sc != nil {
			_ = sc.Stop(ctx)
		}
	}()
	if !step("restore into a scratch directory", func() (string, error) {
		err := e.Restore(ctx, lin, ref, engine.RecoveryTarget{Kind: engine.TargetImmediate}, dir, engine.RestoreOpts{BinDir: e.opts.BinDir, RestoreID: scratchRestoreID(scratchDir),
			Scratch: true, SkipVerify: level < engine.VerifyCombined, WorkDir: filepath.Join(scratchDir, "chain")})
		if err != nil {
			return "", err
		}
		if level == engine.VerifyCombined {
			return "combined and checked with pg_verifybackup", nil
		}
		return "combined", nil
	}) {
		return res, ctx.Err()
	}
	if !step("start and recover to the end of the backup", func() (string, error) {
		var err error
		if sc, err = e.StartScratch(ctx, dir, e.opts.BinDir); err != nil {
			return "", err
		}
		if err := sc.WaitPaused(ctx, 10*time.Minute); err != nil {
			return "", err
		}
		return "paused at the target, not promoted", nil
	}) {
		return res, ctx.Err()
	}
	if step("a session in every database", func() (string, error) { return sessionChecks(ctx, sc) }) && lim.AmcheckRelations > 0 {
		step(fmt.Sprintf("amcheck of the %d largest relations of each database", lim.AmcheckRelations), func() (string, error) {
			return amcheck(ctx, sc, e.opts.BinDir, lim.AmcheckRelations)
		})
	}
	return res, ctx.Err()
}

// amcheckName is a name that pg_amcheck takes as a pattern without quoting; any other is counted and left out of the sample.
var amcheckName = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)

// amcheck runs pg_amcheck on the n largest tables and materialized views of each database of the scratch instance, and on the system catalogs, in the databases that have
// the extension (a scratch instance is read-only: the extension cannot be installed there). A database that lacks it is named in the detail, never counted as checked: the
// step proves only what it ran.
func amcheck(ctx context.Context, sc *Scratch, bin string, n int) (string, error) {
	c, err := sc.Conn(ctx, "postgres")
	if err != nil {
		return "", err
	}
	rows, err := c.Query(ctx, `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY 1`)
	if err != nil {
		_ = c.Close(ctx)
		return "", err
	}
	var dbs []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			_ = c.Close(ctx)
			return "", err
		}
		dbs = append(dbs, d)
	}
	rows.Close()
	_ = c.Close(ctx)
	var checked, without []string
	relations := 0
	for _, db := range dbs {
		dc, err := sc.Conn(ctx, db)
		if err != nil {
			return "", fmt.Errorf("database %s: %w", db, err)
		}
		var has bool
		if err := dc.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'amcheck')`).Scan(&has); err != nil {
			_ = dc.Close(ctx)
			return "", fmt.Errorf("database %s: %w", db, err)
		}
		if !has {
			_ = dc.Close(ctx)
			without = append(without, db)
			continue
		}
		rs, err := dc.Query(ctx, `SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('r', 'm') AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast') ORDER BY pg_relation_size(c.oid) DESC, c.oid LIMIT $1`, n)
		if err != nil {
			_ = dc.Close(ctx)
			return "", fmt.Errorf("database %s: %w", db, err)
		}
		args := []string{"-h", sc.SocketDir, "-p", strconv.Itoa(sc.Port), "-U", "kingresd", "--database=" + db, "--schema=pg_catalog"}
		for rs.Next() {
			var sch, rel string
			if err := rs.Scan(&sch, &rel); err != nil {
				rs.Close()
				_ = dc.Close(ctx)
				return "", err
			}
			if amcheckName.MatchString(sch) && amcheckName.MatchString(rel) {
				args = append(args, "--relation="+db+"."+sch+"."+rel)
				relations++
			}
		}
		rs.Close()
		_ = dc.Close(ctx)
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_amcheck"), args...) //nolint:gosec // the programs of the PostgreSQL install
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("pg_amcheck found a problem in database %s: %w: %s", db, err, tail(strings.TrimSpace(string(out)), 1500))
		}
		checked = append(checked, db)
	}
	switch {
	case len(checked) == 0:
		return fmt.Sprintf("nothing was checked: the extension amcheck is not installed in %s (CREATE EXTENSION amcheck in a database to have it checked)", strings.Join(without, ", ")), nil
	case len(without) > 0:
		return fmt.Sprintf("the system catalogs and %d relation(s) of %s are sound; not checked, the extension amcheck is not installed in: %s", relations, strings.Join(checked, ", "), strings.Join(without, ", ")), nil
	}
	return fmt.Sprintf("the system catalogs and %d relation(s) of %s are sound", relations, strings.Join(checked, ", ")), nil
}

// scratchRestoreID is the id of the state file of the restore of a scratch directory: a number made from the directory name, above the instance ids.
func scratchRestoreID(dir string) int {
	h := sha256.Sum256([]byte(dir))
	return 1000000 + int(h[0])<<16 + int(h[1])<<8 + int(h[2])
}

func verifyObjects(ctx context.Context, st repo.Store, l repo.Lineage, rec repo.BackupRecord) (string, error) {
	pre := repo.BackupPrefix(l, rec.Label) + repo.BackupDataDir
	objs, err := st.List(ctx, pre)
	if err != nil {
		return "", err
	}
	if int64(len(objs)) != rec.Files {
		return "", fmt.Errorf("%d file(s) in the repository, %d in the record", len(objs), rec.Files)
	}
	var total int64
	for _, o := range objs {
		total += o.Size
		// a listing does not carry the digest the store recorded when it wrote the object: it is read per object (a sidecar), and an object without one cannot be proven
		oi, err := st.Stat(ctx, o.Key)
		if err != nil {
			return "", fmt.Errorf("%s: %w", o.Key, err)
		}
		if oi.SHA256 == "" {
			return "", fmt.Errorf("%s has no recorded digest", strings.TrimPrefix(o.Key, pre+"/"))
		}
		got, n, err := hashObject(ctx, st, o.Key)
		if err != nil {
			return "", fmt.Errorf("%s: %w", o.Key, err)
		}
		if n != oi.Size || got != oi.SHA256 {
			return "", fmt.Errorf("%s does not have the digest that was recorded when it was written", strings.TrimPrefix(o.Key, pre+"/"))
		}
	}
	if total != rec.StoredBytes {
		return "", fmt.Errorf("the files hold %d bytes, the record says %d", total, rec.StoredBytes)
	}
	mi, err := st.Stat(ctx, repo.BackupDataKey(l, rec.Label, "backup_manifest"))
	if err != nil {
		return "", fmt.Errorf("the manifest: %w", err)
	}
	if rec.ManifestSHA256 != "" && mi.SHA256 != "" && mi.SHA256 != rec.ManifestSHA256 {
		return "", errors.New("the manifest is not the one the record names")
	}
	return fmt.Sprintf("%d file(s), %d bytes", len(objs), total), nil
}

func hashObject(ctx context.Context, st repo.Store, key string) (string, int64, error) {
	rc, _, err := st.Get(ctx, key)
	if err != nil {
		return "", 0, err
	}
	defer rc.Close()
	h := sha256.New()
	n, err := io.Copy(h, rc)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func verifyBackupWAL(ctx context.Context, st repo.Store, l repo.Lineage, rec repo.BackupRecord) (string, error) {
	seg := uint64(rec.WALSegmentSize)
	if seg == 0 {
		seg = DefaultWALSegmentSize
	}
	need, err := repo.RequiredSegments(rec.WALRanges, seg)
	if err != nil {
		return "", err
	}
	for _, n := range need {
		ok, err := repo.HasWAL(ctx, st, l, n)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", fmt.Errorf("the segment %s that the backup needs is not in the archive", n)
		}
	}
	return fmt.Sprintf("%d segment(s), %s to %s", len(need), need[0], need[len(need)-1]), nil
}

// verifyArchiveAfter checks that no segment is missing between the end of the backup and the newest segment of the lineage: a restore to a later point needs them all.
func verifyArchiveAfter(ctx context.Context, st repo.Store, l repo.Lineage, rec repo.BackupRecord) (string, error) {
	seg := uint64(rec.WALSegmentSize)
	if seg == 0 {
		seg = DefaultWALSegmentSize
	}
	end, err := repo.ParseLSN(rec.EndLSN)
	if err != nil {
		return "", err
	}
	tls, err := repo.InspectArchive(ctx, st, l, seg)
	if err != nil {
		return "", err
	}
	endSeg := repo.SegmentName(rec.Timeline, end, seg)
	endW, err := repo.ParseWALName(endSeg)
	if err != nil {
		return "", err
	}
	endNo := repo.SegmentNumber(endW, seg)
	count := 0
	for _, t := range tls {
		if t.Timeline < rec.Timeline {
			continue
		}
		count += t.Count
		for _, g := range t.Gaps {
			w, err := repo.ParseWALName(g)
			if err != nil {
				return "", err
			}
			if t.Timeline > rec.Timeline || repo.SegmentNumber(w, seg) >= endNo {
				return "", fmt.Errorf("the segment %s is missing from the archive after the end of the backup", g)
			}
		}
	}
	return fmt.Sprintf("no gap in %d segment(s) from %s on", count, endSeg), nil
}

// sessionChecks runs the checks of a session in the paused scratch instance: every database that accepts connections answers a query and its catalogue can be read.
func sessionChecks(ctx context.Context, sc *Scratch) (string, error) {
	c, err := sc.Conn(ctx, "postgres")
	if err != nil {
		return "", err
	}
	rows, err := c.Query(ctx, `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate ORDER BY 1`)
	if err != nil {
		_ = c.Close(ctx)
		return "", err
	}
	var dbs []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			_ = c.Close(ctx)
			return "", err
		}
		dbs = append(dbs, n)
	}
	rows.Close()
	_ = c.Close(ctx)
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, db := range dbs {
		dc, err := sc.Conn(ctx, db)
		if err != nil {
			return "", fmt.Errorf("database %s: %w", db, err)
		}
		var one, classes int
		qerr := dc.QueryRow(ctx, `SELECT 1, (SELECT count(*) FROM pg_class)::int`).Scan(&one, &classes)
		_ = dc.Close(ctx)
		if qerr != nil {
			return "", fmt.Errorf("database %s: %w", db, qerr)
		}
		if classes == 0 {
			return "", fmt.Errorf("database %s has an empty catalogue", db)
		}
	}
	return fmt.Sprintf("%d database(s): %s", len(dbs), strings.Join(dbs, ", ")), nil
}
