// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/repo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
)

// CodeIncrementalNeedsPrimary is the code of an incremental backup that was asked of a standby: the WAL summaries live in the primary only (design 9.1a, 10.1).
const CodeIncrementalNeedsPrimary = "incremental_needs_primary"

// facts are what a backup asks the instance before it starts.
type facts struct {
	SystemIdentifier string
	VersionNum       int
	SegmentSize      uint64
	InRecovery       bool
	SummarizeWAL     bool
}

func (e *Engine) connect(ctx context.Context, inst engine.InstanceRef) (*pgx.Conn, error) {
	db := inst.Database
	if db == "" {
		db = "postgres"
	}
	dsn, err := pgconninfo.Format(pgconninfo.Pair{Key: "host", Value: inst.Host}, pgconninfo.Pair{Key: "port", Value: strconv.Itoa(inst.Port)},
		pgconninfo.Pair{Key: "dbname", Value: db}, pgconninfo.Pair{Key: "user", Value: inst.User},
		pgconninfo.Pair{Key: "sslmode", Value: "disable"}, pgconninfo.Pair{Key: "connect_timeout", Value: "10"}, pgconninfo.Pair{Key: "application_name", Value: "kingres-backup"})
	if err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("the connection to %s: %v", inst, err) // a parse error can quote the string: leave the cause out
	}
	cfg.Password = inst.Password.Value() // set on the struct and not formatted into the string (credential store, G2)
	return pgx.ConnectConfig(ctx, cfg)
}

func readFacts(ctx context.Context, c *pgx.Conn) (facts, error) {
	var f facts
	var seg int64
	var summarize string
	err := c.QueryRow(ctx, `SELECT (SELECT system_identifier::text FROM pg_control_system()), current_setting('server_version_num')::int,
		(SELECT bytes_per_wal_segment::bigint FROM pg_control_init()), pg_is_in_recovery(), current_setting('summarize_wal')`).
		Scan(&f.SystemIdentifier, &f.VersionNum, &seg, &f.InRecovery, &summarize)
	if err != nil {
		return f, err
	}
	f.SegmentSize = uint64(seg)
	f.SummarizeWAL = summarize == "on"
	return f, nil
}

// Backup implements engine.Engine. An incremental backup that fails is taken again as a full one when opts.FallbackToFull says so, and the record says why.
func (e *Engine) Backup(ctx context.Context, inst engine.InstanceRef, lin engine.Lineage, kind engine.BackupKind, opts engine.BackupOpts) (engine.BackupRef, error) {
	ref, err := e.backupOnce(ctx, inst, lin, kind, opts, "")
	if err == nil || kind != engine.Incremental || !opts.FallbackToFull || ctx.Err() != nil {
		return ref, err
	}
	var ee *engine.Error
	if errors.As(err, &ee) && ee.Code == CodeIncrementalNeedsPrimary {
		return ref, err // a full backup of a standby is possible, but the caller asked for the other thing: it decides
	}
	return e.backupOnce(ctx, inst, lin, engine.Full, opts, "the incremental backup failed: "+firstLine(err.Error()))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// watchReader reads the stream of the child. It rate-limits the read, counts the bytes, and records since when a read has been waiting, so that the silence of the
// child (the server waits for the end segment to be archived after the last file) can be told from the time the uploader needs for a file.
type watchReader struct {
	r        io.Reader
	rate     int64
	start    time.Time
	total    atomic.Int64
	waitFrom atomic.Int64 // unix nanoseconds of the start of the read in progress, 0 when none
}

func (w *watchReader) Read(p []byte) (int, error) {
	if w.rate > 0 {
		if w.start.IsZero() {
			w.start = time.Now()
		}
		// keep the average rate: sleep until the bytes read so far are allowed
		if ahead := time.Duration(float64(w.total.Load())/float64(w.rate)*float64(time.Second)) - time.Since(w.start); ahead > 0 {
			time.Sleep(ahead)
		}
	}
	w.waitFrom.Store(time.Now().UnixNano())
	n, err := w.r.Read(p)
	w.waitFrom.Store(0)
	w.total.Add(int64(n))
	return n, err
}

// waiting returns how long the current read has been waiting, 0 when none is.
func (w *watchReader) waiting() time.Duration {
	f := w.waitFrom.Load()
	if f == 0 {
		return 0
	}
	return time.Since(time.Unix(0, f))
}

// countReader counts the bytes of an entry that is uploaded.
type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := 64<<10 - l.buf.Len(); room > 0 {
		if len(p) > room {
			l.buf.Write(p[:room])
		} else {
			l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(l.buf.String())
}

type manifestFile struct {
	WALRanges []struct {
		Timeline uint32 `json:"Timeline"`
		StartLSN string `json:"Start-LSN"`
		EndLSN   string `json:"End-LSN"`
	} `json:"WAL-Ranges"`
}

func childEnv(inst engine.InstanceRef) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "PG") && strings.Contains(kv, "=") && !strings.HasPrefix(kv, "PGDATA") {
			continue // nothing of the caller's PG* environment reaches the tool: the connection is the one given
		}
		env = append(env, kv)
	}
	return append(env, "PGHOST="+inst.Host, "PGPORT="+strconv.Itoa(inst.Port), "PGUSER="+inst.User, "PGPASSWORD="+inst.Password.Value(), "PGCONNECT_TIMEOUT=10",
		"PGSSLMODE=disable")
}

func (e *Engine) backupOnce(ctx context.Context, inst engine.InstanceRef, lin engine.Lineage, kind engine.BackupKind, opts engine.BackupOpts, fallbackReason string) (engine.BackupRef, error) {
	clock := opts.Now
	if clock == nil {
		clock = time.Now
	}
	l := lin.Ref()
	if err := l.Validate(); err != nil {
		return engine.BackupRef{}, err
	}
	if kind != engine.Full && kind != engine.Incremental {
		return engine.BackupRef{}, fmt.Errorf("unknown backup kind %q", kind)
	}
	if kind == engine.Incremental && inst.Role != "primary" {
		return engine.BackupRef{}, engine.Errorf(CodeIncrementalNeedsPrimary, "an incremental backup is taken from the primary of the group only: the WAL summaries live there (design 9.1a)")
	}
	st, err := e.Store(lin.Repository)
	if err != nil {
		return engine.BackupRef{}, err
	}
	ident, err := repo.ReadIdentity(ctx, st)
	if err != nil {
		return engine.BackupRef{}, engine.Errorf(engine.CodeRepositoryNotReady, "the repository has no readable identity file: %v", err)
	}
	if lin.Repository.ClusterID != "" && ident.ClusterID != lin.Repository.ClusterID {
		return engine.BackupRef{}, fmt.Errorf("%w: the identity file names another cluster", repo.ErrBelongsToAnotherCluster)
	}
	conn, err := e.connect(ctx, inst)
	if err != nil {
		return engine.BackupRef{}, err
	}
	f, err := readFacts(ctx, conn)
	_ = conn.Close(context.WithoutCancel(ctx))
	if err != nil {
		return engine.BackupRef{}, fmt.Errorf("reading the facts of %s: %w", inst, err)
	}
	if f.SystemIdentifier != l.SystemIdentifier {
		return engine.BackupRef{}, engine.Errorf(engine.CodeLineageMismatch, "the instance has system identifier %s, the lineage %s", f.SystemIdentifier, l.SystemIdentifier)
	}
	if (inst.Role == "primary") == f.InRecovery {
		return engine.BackupRef{}, engine.Errorf(engine.CodeInstanceRoleChanged, "the instance was a %s when the backup was asked for and is in recovery: %v", inst.Role, f.InRecovery)
	}
	major := f.VersionNum / 10000

	var parent *repo.BackupRecord
	if kind == engine.Incremental {
		if !f.SummarizeWAL {
			return engine.BackupRef{}, engine.Errorf(engine.CodeIncrementalFailed, "summarize_wal is off in the instance: it has no WAL summaries to find the changed blocks with")
		}
		recs, _, err := repo.ListBackups(ctx, st, l)
		if err != nil {
			return engine.BackupRef{}, err
		}
		if len(recs) == 0 {
			return engine.BackupRef{}, engine.Errorf(engine.CodeNoParent, "the lineage has no complete backup to be the parent of an incremental one")
		}
		p := recs[len(recs)-1]
		if p.PGMajor != major {
			return engine.BackupRef{}, engine.Errorf(engine.CodeNoParent, "the parent %s was made by PostgreSQL %d and the instance is %d", p.Label, p.PGMajor, major)
		}
		parent = &p
	}

	label, err := freeLabel(ctx, st, l, clock(), kind == engine.Incremental)
	if err != nil {
		return engine.BackupRef{}, err
	}
	prefix := repo.BackupPrefix(l, label)
	started := clock()
	cleanup := func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		_, _ = repo.DeletePrefix(c, st, strings.TrimSuffix(prefix, "/"))
	}

	args := []string{"-D", "-", "-Ft", "-X", "none", "--manifest-checksums=SHA256", "-w", "--label=" + label, "--no-sync"}
	if opts.Fast {
		args = append(args, "--checkpoint=fast")
	} else {
		args = append(args, "--checkpoint=spread")
	}
	if parent != nil {
		work := opts.WorkDir
		if work == "" {
			work, err = os.MkdirTemp("", "kingres-backup-")
			if err != nil {
				return engine.BackupRef{}, err
			}
			defer os.RemoveAll(work)
		} else if err := os.MkdirAll(work, 0o700); err != nil {
			return engine.BackupRef{}, err
		}
		mp := filepath.Join(work, "parent-manifest-"+label)
		if err := fetchToFile(ctx, st, repo.BackupDataKey(l, parent.Label, "backup_manifest"), mp); err != nil {
			return engine.BackupRef{}, fmt.Errorf("the manifest of the parent %s: %w", parent.Label, err)
		}
		defer os.Remove(mp)
		args = append(args, "--incremental="+mp)
	}

	cctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	cmd := exec.CommandContext(cctx, filepath.Join(inst.BinDir, "pg_basebackup"), args...)
	cmd.Env = childEnv(inst)
	stderr := &limitedBuffer{}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return engine.BackupRef{}, err
	}
	if err := cmd.Start(); err != nil {
		return engine.BackupRef{}, engine.Errorf(engine.CodeBackupToolFailed, "starting pg_basebackup: %v", err)
	}
	rd := &watchReader{r: stdout, rate: opts.RateLimitBytesPerSec}

	switchEvery := opts.SwitchWALInterval
	if switchEvery <= 0 {
		switchEvery = 30 * time.Second
	}
	deadline := opts.EndSegmentDeadline
	if deadline <= 0 {
		deadline = 15 * time.Minute
	}
	switcher := inst
	if opts.Primary != nil {
		switcher = *opts.Primary
	}
	// the segment switch is made by the callback when there is one (a standby whose primary runs on another server), else on the primary or the instance itself
	doSwitch := func(c context.Context) {
		if opts.SwitchWAL != nil {
			_ = opts.SwitchWAL(c)
			return
		}
		e.switchWAL(c, switcher)
	}
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		tick := time.NewTicker(minDuration(switchEvery/4, time.Second))
		defer tick.Stop()
		lastSwitch := time.Time{}
		for {
			select {
			case <-cctx.Done():
				return
			case <-tick.C:
			}
			if rd.total.Load() == 0 {
				continue // the checkpoint of the start is not the wait for the end segment
			}
			w := rd.waiting()
			if w >= deadline {
				cancel(engine.Errorf(engine.CodeWALMissing, "the end segment did not reach the repository within %s", deadline))
				return
			}
			if w >= switchEvery && time.Since(lastSwitch) >= switchEvery {
				lastSwitch = time.Now()
				doSwitch(cctx)
			}
		}
	}()
	finishWatch := func() { cancel(nil); <-watchDone }

	rec := repo.BackupRecord{Lineage: l, Label: label, Kind: string(kind), PGMajor: major, WALSegmentSize: int64(f.SegmentSize), SourceInstance: inst.ID, SourceRole: inst.Role,
		StartedAt: started.UTC(), FallbackReason: fallbackReason}
	if parent != nil {
		rec.ParentLabel = parent.Label
	}
	report := func(phase string) {
		if opts.Progress != nil {
			opts.Progress(engine.Progress{Label: label, Phase: phase, Files: rec.Files, Bytes: rec.SizeBytes})
		}
	}
	fail := func(err error) (engine.BackupRef, error) {
		cancel(err)
		_ = cmd.Wait()
		<-watchDone
		cleanup()
		if cause := context.Cause(cctx); cause != nil && !errors.Is(cause, context.Canceled) {
			var ee *engine.Error
			if errors.As(cause, &ee) && ee.Code == engine.CodeWALMissing {
				return engine.BackupRef{}, cause
			}
		}
		return engine.BackupRef{}, err
	}

	report("files")
	var manifestBytes bytes.Buffer
	tr := tar.NewReader(rd)
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(e.toolError(kind, stderr, fmt.Errorf("reading the stream of pg_basebackup: %w", err)))
		}
		name, err := repo.CleanMemberName(hdr.Name)
		if err != nil {
			return fail(err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			rec.Dirs = append(rec.Dirs, name)
		case tar.TypeReg:
			cr := &countReader{r: tr}
			if name == "backup_manifest" {
				// the manifest is kept in memory as it is stored: the backup reads it to record its WAL ranges, and a repository that this server cannot read back must not stop it
				cr = &countReader{r: io.TeeReader(tr, &limitedCapture{buf: &manifestBytes, max: maxManifestBytes})}
			}
			if _, err := st.Put(ctx, repo.BackupDataKey(l, label, name), cr, repo.PutOptions{Relaxed: true, Size: hdr.Size}); err != nil {
				return fail(fmt.Errorf("storing %s: %w", name, err))
			}
			seen[name] = true
			rec.Files++
			rec.SizeBytes += cr.n
			rec.StoredBytes += cr.n
			if rec.Files%64 == 0 {
				report("files")
			}
		case tar.TypeSymlink:
			return fail(engine.Errorf(engine.CodeTablespaces, "the backup holds a symbolic link (%s): a data directory with a tablespace is not backed up by this build", name))
		default:
			return fail(fmt.Errorf("the stream of pg_basebackup holds a member of type %q (%s) that a backup does not store", string(hdr.Typeflag), name))
		}
	}
	_, _ = io.Copy(io.Discard, rd) // the padding of the archive
	waitErr := cmd.Wait()
	finishWatch()
	if cause := context.Cause(cctx); cause != nil {
		var ee *engine.Error
		if errors.As(cause, &ee) {
			cleanup()
			return engine.BackupRef{}, cause
		}
	}
	if waitErr != nil {
		if ctx.Err() != nil {
			cleanup()
			return engine.BackupRef{}, ctx.Err()
		}
		cleanup()
		return engine.BackupRef{}, e.toolError(kind, stderr, fmt.Errorf("pg_basebackup: %v", waitErr))
	}
	if !seen["backup_manifest"] || !seen["backup_label"] {
		cleanup()
		return engine.BackupRef{}, engine.Errorf(engine.CodeBackupToolFailed, "the stream of pg_basebackup has no backup_label or no backup_manifest")
	}

	report("waiting for the end segment")
	oi, err := st.Stat(ctx, repo.BackupDataKey(l, label, "backup_manifest"))
	if err != nil {
		cleanup()
		return engine.BackupRef{}, err
	}
	rec.ManifestSHA256 = oi.SHA256
	var mf manifestFile
	if manifestBytes.Len() > 0 && manifestBytes.Len() <= maxManifestBytes {
		if err := json.Unmarshal(manifestBytes.Bytes(), &mf); err != nil {
			cleanup()
			return engine.BackupRef{}, fmt.Errorf("the manifest of the backup: %w", err)
		}
	} else if mf, err = readManifest(ctx, st, repo.BackupDataKey(l, label, "backup_manifest")); err != nil {
		cleanup()
		return engine.BackupRef{}, err
	}
	for _, r := range mf.WALRanges {
		rec.WALRanges = append(rec.WALRanges, repo.WALRange{Timeline: r.Timeline, StartLSN: r.StartLSN, EndLSN: r.EndLSN})
	}
	if len(rec.WALRanges) == 0 {
		cleanup()
		return engine.BackupRef{}, engine.Errorf(engine.CodeBackupToolFailed, "the manifest has no WAL range")
	}
	first, last := rec.WALRanges[0], rec.WALRanges[len(rec.WALRanges)-1]
	rec.StartLSN, rec.EndLSN, rec.Timeline = first.StartLSN, last.EndLSN, last.Timeline
	need, err := repo.RequiredSegments(rec.WALRanges, f.SegmentSize)
	if err != nil {
		cleanup()
		return engine.BackupRef{}, err
	}
	// the history files of the timelines the instance went through are in the archive before the backup is published (issue 73): an instance that was promoted before
	// archiving was on never sent its own, and no restore point on its timeline can be planned without it. A failure is left to the restore plan to name.
	_, _ = e.pushHistory(ctx, inst, lin, st)
	if err := e.awaitSegments(ctx, st, l, need, doSwitch, switchEvery, deadline); err != nil {
		cleanup()
		return engine.BackupRef{}, err
	}
	// the source is checked again at the end (design 10.1): a primary that was demoted meanwhile ends the backup
	if c, err := e.connect(ctx, inst); err == nil {
		now, ferr := readFacts(ctx, c)
		_ = c.Close(context.WithoutCancel(ctx))
		if ferr == nil && (inst.Role == "primary") == now.InRecovery {
			cleanup()
			return engine.BackupRef{}, engine.Errorf(engine.CodeInstanceRoleChanged, "the instance changed its role during the backup")
		}
	}

	sort.Strings(rec.Dirs)
	rec.FinishedAt = clock().UTC()
	report("publishing")
	if s, ok := st.(repo.Syncer); ok {
		if err := s.SyncAll(ctx); err != nil {
			cleanup()
			return engine.BackupRef{}, fmt.Errorf("flushing the backup to disk: %w", err)
		}
	}
	if err := repo.WriteBackupComplete(ctx, st, rec); err != nil {
		cleanup()
		return engine.BackupRef{}, fmt.Errorf("publishing the backup: %w", err)
	}
	if _, err := repo.WriteCatalog(ctx, st, rec.FinishedAt, "backup", l.Dir()+"-"+label, rec); err != nil {
		return engine.BackupRef{}, fmt.Errorf("the catalogue object of the backup: %w", err)
	}
	return engine.BackupRef{Lineage: lin, Label: label}, nil
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// toolError says what pg_basebackup's own message means in the codes of the contract.
func (e *Engine) toolError(kind engine.BackupKind, stderr *limitedBuffer, cause error) error {
	msg := stderr.String()
	switch {
	case strings.Contains(msg, "can only write single tablespace to stdout"), strings.Contains(msg, "tablespace"):
		return engine.Errorf(engine.CodeTablespaces, "the instance has a tablespace: %s", firstLine(msg))
	case kind == engine.Incremental:
		return engine.Errorf(engine.CodeIncrementalFailed, "%s: %s", cause, firstLine(msg))
	}
	return engine.Errorf(engine.CodeBackupToolFailed, "%s: %s", cause, firstLine(msg))
}

func freeLabel(ctx context.Context, st repo.Store, l repo.Lineage, t time.Time, incremental bool) (string, error) {
	taken, err := st.Children(ctx, repo.BackupLineagePrefix(l))
	if err != nil {
		return "", err
	}
	set := map[string]bool{}
	for _, n := range taken {
		set[strings.TrimSuffix(n, "/")] = true
	}
	for i := 0; i < 120; i++ {
		label := repo.NewLabel(t.Add(time.Duration(i)*time.Second), incremental)
		if !set[label] {
			return label, nil
		}
	}
	return "", errors.New("no free backup label within two minutes")
}

func fetchToFile(ctx context.Context, st repo.Store, key, path string) error {
	rc, _, err := st.Get(ctx, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, rc); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func readManifest(ctx context.Context, st repo.Store, key string) (manifestFile, error) {
	rc, _, err := st.Get(ctx, key)
	if err != nil {
		return manifestFile{}, err
	}
	defer rc.Close()
	var m manifestFile
	if err := json.NewDecoder(rc).Decode(&m); err != nil {
		return manifestFile{}, fmt.Errorf("the manifest of the backup: %w", err)
	}
	return m, nil
}

// switchWAL asks the primary to close the segment it is writing, so that the end segment of a backup is archived without waiting for archive_timeout; an error is
// ignored (a standby cannot switch, and an idle primary has nothing to switch).
func (e *Engine) switchWAL(ctx context.Context, inst engine.InstanceRef) {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := e.connect(c, inst)
	if err != nil {
		return
	}
	defer conn.Close(context.WithoutCancel(ctx))
	_, _ = conn.Exec(c, `SELECT pg_switch_wal()`)
}

// awaitSegments waits until every segment of need is in the archive of the lineage, switching WAL on the primary every interval, and fails with wal_missing at the
// deadline. A backup whose end segment is not in the repository is not a backup (design 10.2).
func (e *Engine) awaitSegments(ctx context.Context, st repo.Store, l repo.Lineage, need []string, doSwitch func(context.Context), every, deadline time.Duration) error {
	end := time.Now().Add(deadline)
	lastSwitch := time.Now()
	for {
		var missing []string
		for _, n := range need {
			ok, err := repo.HasWAL(ctx, st, l, n)
			if err != nil {
				return err
			}
			if !ok {
				missing = append(missing, n)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		if time.Now().After(end) {
			return engine.Errorf(engine.CodeWALMissing, "%d WAL segment(s) the backup needs are not in the repository after %s (first: %s)", len(missing), deadline, missing[0])
		}
		if time.Since(lastSwitch) >= every {
			lastSwitch = time.Now()
			doSwitch(ctx)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
