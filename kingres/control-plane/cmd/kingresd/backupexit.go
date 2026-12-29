// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/abandon"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restoreinst"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// The local exits of the WAL archive (design 9.5), for a server whose archive cannot be drained and whose control plane may not be able to reach its own database:
//
//	kingresd -abandon-archive <instance> -confirm "<instance> abandon" -reason "<why>" <the settings of the server>
//	kingresd -summaries-off  <instance> -confirm "<instance> summaries-off" -reason "<why>" <the settings of the server>
//
// They run as the service user, need no system database and no running kingresd (they work while it runs, which is why they do not take the lock of the data directory:
// the files they change are written by rename and the instance is reloaded over its own socket). kingres-cli backup archive abandon --local and backup summaries off
// --local call this same code. Each writes a line in the journal before it changes anything; the control plane reads the journal when it is back, marks the lineage
// chain_broken, raises the alert and audits the act with the actor and the reason.
//
// A third command, kingresd -rollback-restore <restore> -confirm "<restore> rollback" -reason "<why>", is the local rollback of a restore of a cluster that failed before the map
// group was promoted (restoreinst.LocalRollback): it needs the journal and the marker of the restore on this server and nothing else. It is run on every server of the cluster,
// the one that ran the restore first. Unlike the two exits above it takes the lock of the data directory, so kingresd must be stopped: it is the process that would otherwise
// start the instances and take the steps of the restore itself.

// backupExitArgs are the words of the command; they are no settings of the server.
type backupExitArgs struct {
	kind            string // abandon.KindArchive, abandon.KindSummaries or kindRestoreRollback, "" when no exit is asked for
	instance        int    // the id of the restore for kindRestoreRollback
	confirm, reason string
}

// kindRestoreRollback is the local rollback of a restore of a cluster.
const kindRestoreRollback = "restore-rollback"

// splitBackupExit takes -abandon-archive <id>, -summaries-off <id>, -confirm <text> and -reason <text> (each also as -name=value) out of the arguments.
func splitBackupExit(args []string) (rest []string, x backupExitArgs, err error) {
	name := func(a string) string { return strings.TrimLeft(strings.SplitN(a, "=", 2)[0], "-") }
	isFlag := func(a string) bool { return strings.HasPrefix(a, "-") && len(a) > 1 }
	value := func(i *int, n string) (string, error) {
		a := args[*i]
		if _, v, ok := strings.Cut(a, "="); ok {
			return v, nil
		}
		if *i+1 < len(args) {
			*i++
			return args[*i], nil
		}
		return "", fmt.Errorf("-%s needs a value", n)
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !isFlag(a) {
			rest = append(rest, a)
			continue
		}
		n := name(a)
		switch n {
		case "abandon-archive", "summaries-off", "rollback-restore", "resume-restore":
			v, err := value(&i, n)
			if err != nil {
				return nil, x, err
			}
			id, err := strconv.Atoi(v)
			if err != nil || id < 0 {
				return nil, x, fmt.Errorf("-%s needs the id of an instance of this server (of a restore for -rollback-restore and -resume-restore)", n)
			}
			if x.kind != "" {
				return nil, x, errors.New("-abandon-archive, -summaries-off, -rollback-restore and -resume-restore are four commands: give one")
			}
			x.kind, x.instance = abandon.KindArchive, id
			switch n {
			case "summaries-off":
				x.kind = abandon.KindSummaries
			case "rollback-restore":
				x.kind = kindRestoreRollback
			case "resume-restore":
				x.kind = kindRestoreResume
			}
		case "confirm", "reason":
			v, err := value(&i, n)
			if err != nil {
				return nil, x, err
			}
			if n == "confirm" {
				x.confirm = v
			} else {
				x.reason = v
			}
		default:
			rest = append(rest, a)
		}
	}
	if x.kind == "" && (x.confirm != "" || x.reason != "") {
		return nil, x, errors.New("-confirm and -reason belong to -abandon-archive, -summaries-off, -rollback-restore and -resume-restore")
	}
	return rest, x, nil
}

// backupExit runs the exit on this server.
func backupExit(cfg config.Config, x backupExitArgs, out io.Writer) error {
	root := filepath.Join(cfg.DataDir, cluster.InstancesDir)
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not the data directory of a KingresDB server (it has no %s directory)", cfg.DataDir, cluster.InstancesDir)
	}
	bin, found, err := cluster.ResolveBinDir(cfg.PGBinDir)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("no PostgreSQL programs found (set pg-bin-dir)")
	}
	m, err := instance.New(instance.Options{Root: root, BinDir: bin, SocketDir: cfg.SocketDir})
	if err != nil {
		return err
	}
	actor := "unknown"
	if u, err := user.Current(); err == nil {
		actor = u.Username
	}
	if x.kind == kindRestoreRollback {
		return restoreRollbackLocal(cfg, m, x, actor, out)
	}
	if x.kind == kindRestoreResume {
		return restoreResumeLocal(cfg, m, x, actor, out)
	}
	req := abandon.Request{Instance: x.instance, Confirm: x.confirm, Reason: x.reason, Actor: actor}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var did bool
	if x.kind == abandon.KindSummaries {
		_, did, err = abandon.SummariesOff(ctx, m, cfg.DataDir, req, time.Now())
	} else {
		_, did, err = abandon.Archive(ctx, m, cfg.DataDir, req, time.Now())
	}
	switch {
	case err != nil && did:
		return fmt.Errorf("the exit is recorded and the files are changed, but the instance could not be reloaded (run pg_ctl reload for it, or restart it): %w", err)
	case err != nil:
		return err
	case !did:
		fmt.Fprintf(out, "instance %d is already in that state; nothing was changed\n", x.instance)
	case x.kind == abandon.KindSummaries:
		fmt.Fprintf(out, "instance %d: the WAL summaries are off and the instance was reloaded; the next backup of its group is a full one\n", x.instance)
	default:
		fmt.Fprintf(out, "instance %d: the archive is abandoned and the instance was reloaded; PostgreSQL recycles the held WAL at its next checkpoint; the chain of its lineage is broken and a new full backup is required\n", x.instance)
	}
	return nil
}

// restoreRollbackLocal runs the local rollback of a restore of a cluster on this server (restoreinst.LocalRollback). It takes the lock of the data directory first: with a
// kingresd running, the supervisor and the steps of the restore would work against it.
func restoreRollbackLocal(cfg config.Config, m *instance.Manager, x backupExitArgs, actor string, out io.Writer) error {
	unlock, err := lockDataDirOpts(cfg.DataDir, 0, false)
	if err != nil {
		return fmt.Errorf("stop kingresd on this server first (its instances keep running): the rollback starts the old instances itself and kingresd must not take a step of the restore meanwhile: %w", err)
	}
	defer unlock()
	rs := &restoreinst.Restorer{Host: &restoreinst.ManagerHost{Manager: m, StateDir: cfg.DataDir}}
	req := restoreinst.LocalRollbackRequest{RestoreID: int64(x.instance), Confirm: x.confirm, Reason: x.reason, Actor: actor}
	// the instances start one after the other, and an instance replays its WAL at its start: half an hour for the whole
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	locate := func(group int) ([]restoreinst.Located, error) { return locateGroup(m, group) }
	rep, err := restoreinst.LocalRollback(ctx, cfg.DataDir, rs, m, locate, req, time.Now())
	if err != nil {
		return err
	}
	if rep.AlreadyDone {
		fmt.Fprintf(out, "restore %d was rolled back on this server already; nothing was changed\n", rep.RestoreID)
		return nil
	}
	fmt.Fprintf(out, "restore %d: the old data directories of the instances %v were put back, the instances %v run again, the marker and the restoring marks are lifted and the journal records it\n",
		rep.RestoreID, rep.PutBack, rep.Instances)
	fmt.Fprintf(out, "Run the command on every other server of the cluster too (the restore was run by %q, whose journal is the newest), then start kingresd. Once every server is rolled back the restore ends by itself and is recorded as rolled back; until then the log of kingresd says which servers are missing.\n", rep.Executor)
	return nil
}
