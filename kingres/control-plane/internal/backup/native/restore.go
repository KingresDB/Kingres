// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/archive"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
)

// textEnv is the environment of a PostgreSQL program whose output is matched (pg_controldata, pg_waldump): the
// environment of the server with LC_ALL=C last, so that a locale set for the server cannot translate the texts.
// exec uses the last value of a key that appears twice.
func textEnv() []string { return append(os.Environ(), "LC_ALL=C", "LC_MESSAGES=C") }

// run runs a PostgreSQL program of the major of the backup and returns its combined output on failure.
func run(ctx context.Context, bin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, filepath.Join(bin, name), args...) //nolint:gosec // the programs of the PostgreSQL install the server runs
	cmd.Env = textEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	s := strings.TrimSpace(out.String())
	if len(s) > 4000 {
		s = s[len(s)-4000:]
	}
	if err != nil {
		return s, fmt.Errorf("%s: %w: %s", name, err, s)
	}
	return s, nil
}

var shortZoneRE = regexp.MustCompile(`[0-9:.]([+-][0-9]{2}(?:[0-9]{2})?)$`)

var (
	lsnRE  = regexp.MustCompile(`^[0-9A-Fa-f]{1,8}/[0-9A-Fa-f]{1,8}$`)
	nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)
	// a timestamp as PostgreSQL prints it, with a zone: nothing that can end a quoted string
	timeRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}[ T][0-9:.]{5,15}(Z|[+-][0-9]{2}(:?[0-9]{2})?)?$`)
)

// NormalRecoveryTime reads an RFC 3339 time (a Z or an offset, fractions) and writes it the way recovery_target_time reads it: UTC, a space, microseconds, +00:00.
func NormalRecoveryTime(v string) (string, error) {
	v = strings.Replace(v, "T", " ", 1)
	// the forms that timeRE lets through and PostgreSQL reads: +03, +0330 and +03:30
	if m := shortZoneRE.FindStringSubmatchIndex(v); m != nil {
		z := v[m[2]:m[3]]
		switch len(z) {
		case 3:
			z += ":00"
		case 5:
			z = z[:3] + ":" + z[3:]
		}
		v = v[:m[2]] + z
	}
	t, err := time.Parse("2006-01-02 15:04:05Z07:00", v)
	if err != nil {
		return "", err
	}
	return t.UTC().Truncate(time.Microsecond).Format("2006-01-02 15:04:05.999999") + "+00:00", nil
}

// targetLines returns the recovery lines of a target. No part of the value reaches a configuration file unless it has the exact form of its kind.
func (e *Engine) targetLines(ctx context.Context, lin engine.Lineage, t engine.RecoveryTarget, bin string) ([]string, error) {
	switch t.Kind {
	case engine.TargetImmediate:
		return []string{"recovery_target = 'immediate'"}, nil
	case engine.TargetLSN:
		if !lsnRE.MatchString(t.Value) {
			return nil, fmt.Errorf("the recovery target %q is not an LSN", t.Value)
		}
		return []string{"recovery_target_lsn = '" + t.Value + "'", "recovery_target_inclusive = on"}, nil
	case engine.TargetTime:
		if !timeRE.MatchString(t.Value) {
			return nil, fmt.Errorf("the recovery target %q is not a time", t.Value)
		}
		// PostgreSQL does not read a Z or a T in recovery_target_time (issue 71): the planner already writes the normal form; a value that comes any other way is made one here.
		tv, err := NormalRecoveryTime(t.Value)
		if err != nil {
			return nil, fmt.Errorf("the recovery target %q is not a time: %w", t.Value, err)
		}
		return []string{"recovery_target_time = '" + tv + "'", "recovery_target_inclusive = on"}, nil
	case engine.TargetName:
		if !nameRE.MatchString(t.Value) {
			return nil, fmt.Errorf("the recovery target %q is not a name of a restore point", t.Value)
		}
		return []string{"recovery_target_name = '" + t.Value + "'", "recovery_target_inclusive = on"}, nil
	case engine.TargetLatest:
		lsn, err := e.LastCompleteRecord(ctx, lin, bin)
		if err != nil {
			return nil, err
		}
		return []string{"recovery_target_lsn = '" + lsn + "'", "recovery_target_inclusive = on"}, nil
	}
	return nil, fmt.Errorf("the recovery target kind %q is not known: a restore never runs without an explicit end", t.Kind)
}

var recordLSN = regexp.MustCompile(`\blsn: ([0-9A-Fa-f]+/[0-9A-Fa-f]+),`)

// LastCompleteRecord returns the start LSN of the last WAL record that lies completely inside the archive of the lineage (design 9.2, P19): the newest segment of the
// newest timeline is fetched and read with pg_waldump, which stops at the record that goes on into a segment that is not there.
func (e *Engine) LastCompleteRecord(ctx context.Context, lin engine.Lineage, bin string) (string, error) {
	st, err := e.Store(lin.Repository)
	if err != nil {
		return "", err
	}
	state, err := archiveState(ctx, st, lin.Ref(), DefaultWALSegmentSize)
	if err != nil {
		return "", err
	}
	if len(state.Timelines) == 0 {
		return "", errors.New("the archive of the lineage holds no WAL")
	}
	last := state.Timelines[len(state.Timelines)-1]
	tmp, err := os.MkdirTemp(e.scratchRoot(), "waldump-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	a := archive.Archive{Store: st, Lineage: lin.Ref()}
	if err := a.Fetch(ctx, last.Last, filepath.Join(tmp, last.Last)); err != nil {
		return "", fmt.Errorf("fetching %s: %w", last.Last, err)
	}
	// pg_waldump ends with an error at the record that is not complete: what it printed before is what counts
	cmd := exec.CommandContext(ctx, filepath.Join(bin, "pg_waldump"), "-p", tmp, last.Last) //nolint:gosec // the programs of the PostgreSQL install
	cmd.Env = textEnv()
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	runErr := cmd.Run()
	if err := ctx.Err(); err != nil {
		return "", err // a program that was stopped has printed only the start of the segment: its last record is not the last one
	}
	lsn, err := lastRecordLSN(&stdout, runErr)
	if err != nil {
		return "", fmt.Errorf("pg_waldump of %s: %w", last.Last, err)
	}
	if lsn == "" {
		return "", fmt.Errorf("pg_waldump found no complete record in %s", last.Last)
	}
	return lsn, nil
}

// lastRecordLSN reads the start of the last record that pg_waldump printed. The program ends with status 1 at the record that is not complete, which is the normal end here;
// but a program that could not run, or was killed by a signal, or whose output has a line too long to read, has printed only a part of the segment, and the last record of
// that part would make a restore "to the latest point" stop short without a word.
func lastRecordLSN(out io.Reader, runErr error) (string, error) {
	if runErr != nil {
		var ee *exec.ExitError
		if !errors.As(runErr, &ee) {
			return "", runErr
		}
		if ee.ExitCode() < 0 {
			return "", fmt.Errorf("the program did not end by itself: %w", runErr)
		}
	}
	var lsn string
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 1<<20), 16<<20)
	for sc.Scan() {
		if m := recordLSN.FindStringSubmatch(sc.Text()); m != nil {
			lsn = m[1]
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return lsn, nil
}

func (e *Engine) scratchRoot() string {
	root := e.opts.ScratchRoot
	if root == "" {
		root = filepath.Join(e.opts.DataDir, "restore-scratch")
	}
	_ = os.MkdirAll(root, 0o700)
	return root
}

// Restore implements engine.Engine: it makes the data directory dir of the backup ref, recovered to target with the restore command of the helper and paused there.
// Every file that is downloaded is read through the digest the repository recorded; the chain is combined with pg_combinebackup and the output is checked with
// pg_verifybackup (the restore checks its own work, design 12 level 3). The instance is not started: the caller starts it, with the options of its own.
func (e *Engine) Restore(ctx context.Context, lin engine.Lineage, ref engine.BackupRef, target engine.RecoveryTarget, dir string, o engine.RestoreOpts) error {
	if o.BinDir == "" {
		return errors.New("restore: the PostgreSQL programs are not named")
	}
	if e.opts.DataDir == "" {
		return errors.New("restore: the data directory of kingresd is not known (the helper reads its state file there)")
	}
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("restore: %s exists already: a restore never writes into a directory that is there", dir)
	}
	lines, err := e.targetLines(ctx, lin, target, o.BinDir)
	if err != nil {
		return err
	}
	work := o.WorkDir
	if work == "" {
		work = dir + ".chain"
	}
	defer os.RemoveAll(work)
	dirs, err := e.FetchChain(ctx, lin, ref.Label, work)
	if err != nil {
		return err
	}
	if _, err := run(ctx, o.BinDir, "pg_combinebackup", append([]string{"--no-sync", "-o", dir}, dirs...)...); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	fail := func(err error) error { _ = os.RemoveAll(dir); return err }
	_ = os.RemoveAll(work)
	if !o.SkipVerify {
		if _, err := run(ctx, o.BinDir, "pg_verifybackup", "--no-parse-wal", dir); err != nil {
			return fail(err)
		}
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fail(err)
	}
	_ = os.Remove(filepath.Join(dir, "postmaster.pid"))
	// the helper reads its state from a file of this restore: the repository and the lineage, never anything of the command line
	st := archive.State{Instance: o.RestoreID, State: archive.StateActive, Repository: archive.RepoRef{Kind: lin.Repository.Kind, Path: lin.Repository.Directory, Base: lin.Repository.Base, S3: lin.Repository.S3, RepositoryID: lin.Repository.ID,
		Encryption: lin.Repository.Encryption, Refs: lin.Repository.Refs},
		ClusterID: lin.Repository.ClusterID, Lineage: lin.Ref()}
	id, instance := o.RestoreID, o.StateInstance
	if o.Scratch {
		instance, st.ScratchDir = 0, dir
		if id, err = archive.ClaimScratchState(e.opts.DataDir, st); err != nil {
			return fail(fmt.Errorf("the state file of the restore: %w", err))
		}
	} else if err := archive.WriteState(archive.RestoreStatePath(e.opts.DataDir, id, instance), st); err != nil {
		return fail(fmt.Errorf("the state file of the restore: %w", err))
	}
	restoreLine, ok := engine.RestoreCommandLine(e.opts.Helper, e.opts.DataDir, id, instance)
	if !ok {
		return fail(errors.New("the helper or the data directory is not a plain path: no restore command can be made"))
	}
	if o.Instance {
		return e.finishInstanceRestore(dir, restoreLine, lines, target, o, fail)
	}
	conf := append([]string{"restore_command = '" + strings.ReplaceAll(restoreLine, "'", "''") + "'"}, lines...)
	if target.Timeline != 0 {
		conf = append(conf, "recovery_target_timeline = '"+strconv.FormatUint(uint64(target.Timeline), 10)+"'")
	}
	conf = append(conf, "recovery_target_action = 'pause'", "hot_standby = on", "archive_mode = off", "archive_command = ''", "summarize_wal = off", "archive_timeout = 0")
	if err := e.writeRecoveryConf(dir, conf, o.Scratch, o.BinDir); err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "recovery.signal"), nil, 0o600); err != nil {
		return fail(err)
	}
	return nil
}

// finishInstanceRestore ends a restore whose directory becomes a live instance: the recovery settings go to the caller as start options and to no file.
func (e *Engine) finishInstanceRestore(dir, restoreLine string, lines []string, target engine.RecoveryTarget, o engine.RestoreOpts, fail func(error) error) error {
	if o.StartOptions == nil {
		return fail(errors.New("restore: an instance restore needs a place for the start options"))
	}
	if err := os.Remove(filepath.Join(dir, "postgresql.auto.conf")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(err)
	}
	opts := []string{"restore_command=" + restoreLine}
	for _, l := range lines {
		name, val, _ := strings.Cut(l, " = ")
		opts = append(opts, name+"="+strings.ReplaceAll(strings.Trim(val, "'"), "''", "'"))
	}
	if target.Timeline != 0 {
		opts = append(opts, "recovery_target_timeline="+strconv.FormatUint(uint64(target.Timeline), 10))
	}
	opts = append(opts, "recovery_target_action=pause", "hot_standby=on")
	*o.StartOptions = opts
	if err := os.WriteFile(filepath.Join(dir, "recovery.signal"), nil, 0o600); err != nil {
		return fail(err)
	}
	return nil
}

// writeRecoveryConf puts the recovery settings in the restored directory. An instance that will be promoted gets them in postgresql.auto.conf, after what the backup
// carried; a scratch instance gets a configuration of its own that replaces everything the restored files said (design 15.3: the restored files are deleted first, so
// nothing the live instance carried can act).
func (e *Engine) writeRecoveryConf(dir string, lines []string, scratch bool, bin string) error {
	if !scratch {
		f, err := os.OpenFile(filepath.Join(dir, "postgresql.auto.conf"), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		_, werr := f.WriteString("\n" + strings.Join(lines, "\n") + "\n")
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		return werr
	}
	for _, n := range []string{"postgresql.conf", "postgresql.auto.conf", "kingres-managed.conf", "kingres-override.conf", "pg_hba.conf", "pg_ident.conf"} {
		_ = os.Remove(filepath.Join(dir, n))
	}
	ctl, err := controlValues(dir, bin)
	if err != nil {
		return err
	}
	u, err := user.Current()
	if err != nil {
		return err
	}
	scratchLines := append([]string{
		"listen_addresses = '127.0.0.1'", "max_logical_replication_workers = 0", "fsync = off", "full_page_writes = off", "autovacuum = off", "track_counts = off",
		"shared_buffers = 128MB", "wal_level = replica", "max_wal_senders = " + ctl["max_wal_senders"], "max_connections = " + ctl["max_connections"],
		"max_worker_processes = " + ctl["max_worker_processes"], "max_prepared_transactions = " + ctl["max_prepared_xacts"], "max_locks_per_transaction = " + ctl["max_locks_per_xact"],
		"hba_file = '" + filepath.ToSlash(filepath.Join(dir, "pg_hba.conf")) + "'", "ident_file = '" + filepath.ToSlash(filepath.Join(dir, "pg_ident.conf")) + "'",
	}, lines...)
	if err := os.WriteFile(filepath.Join(dir, "postgresql.conf"), []byte(strings.Join(scratchLines, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	hba := "local all kingresd peer map=scratch\nhost all all 127.0.0.1/32 reject\nhost all all ::1/128 reject\n"
	if err := os.WriteFile(filepath.Join(dir, "pg_hba.conf"), []byte(hba), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "pg_ident.conf"), []byte("scratch "+identToken(u.Username)+" kingresd\n"), 0o600)
}

// identToken writes an operating system user name as one token of pg_ident.conf: a name with a space, a quote, a hash or a comma would be read as two tokens, or as a
// comment, and the scratch instance would refuse the one user that starts it.
func identToken(name string) string {
	if strings.ContainsAny(name, " \t\"#,@\\") {
		return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
	}
	return name
}

// controlValues reads the settings that a hot standby needs at least as high as the primary's (P12) from the control file of the restored directory.
func controlValues(dir, bin string) (map[string]string, error) {
	out, err := run(context.Background(), bin, "pg_controldata", dir)
	if err != nil {
		return nil, err
	}
	want := map[string]string{"max_connections setting": "max_connections", "max_worker_processes setting": "max_worker_processes", "max_wal_senders setting": "max_wal_senders",
		"max_prepared_xacts setting": "max_prepared_xacts", "max_locks_per_xact setting": "max_locks_per_xact"}
	got := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		if name, ok := want[strings.TrimSpace(k)]; ok {
			got[name] = strings.TrimSpace(v)
		}
	}
	for _, n := range want {
		if got[n] == "" {
			return nil, fmt.Errorf("pg_controldata of the restored directory does not say %s", n)
		}
	}
	return got, nil
}
