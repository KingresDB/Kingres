// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/jobs"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restorestate"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// A paused restore of a cluster holds the clients out, and a sign-in is a session of a client: after the groups were promoted nobody can sign in to resume it, and the
// local rollback is refused. kingresd -resume-restore <restore> -confirm "<restore> resume" -reason "<why>" is the way on: it runs on the server of the primary of the map
// group, as the service user, beside the running kingresd, and makes the paused task of the restore pending again, as 'backup restore resume' does.

// kindRestoreResume is the local resume of a restore.
const kindRestoreResume = "restore-resume"

func restoreResumeLocal(cfg config.Config, m *instance.Manager, x backupExitArgs, actor string, out io.Writer) error {
	want := fmt.Sprintf("%d resume", x.instance)
	if x.confirm != want {
		return fmt.Errorf("the confirmation is %q", want)
	}
	if strings.TrimSpace(x.reason) == "" {
		return errors.New("give a reason with -reason")
	}
	if err := windowRefusal(cfg.DataDir, int64(x.instance)); err != nil {
		return err
	}
	// the other ways on, when this one finds nothing to resume or no system database
	hint := restartHint(cfg.DataDir, int64(x.instance))
	located, err := locateGroup(m, 0)
	if err != nil {
		return err
	}
	id := 0
	for _, l := range located {
		if l.Role == instance.RolePrimary {
			id = l.ID
		}
	}
	if id == 0 {
		return errors.New("this server does not run the primary of the map group: run the command on the server that does" + hint)
	}
	managed, err := m.Managed(id)
	if err != nil {
		return err
	}
	socket, err := m.SocketDir(id)
	if err != nil {
		return err
	}
	password, err := os.ReadFile(filepath.Join(cfg.DataDir, cluster.CredentialsFile)) //nolint:gosec // a fixed name in the data directory
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// an instance that is a copy lets the service user in by the user of the process: the password is then not asked for
	dsn, err := pgconninfo.Format(
		pgconninfo.Pair{Key: "host", Value: filepath.ToSlash(socket)},
		pgconninfo.Pair{Key: "port", Value: fmt.Sprint(managed.Port)},
		pgconninfo.Pair{Key: "dbname", Value: sysdb.Database},
		pgconninfo.Pair{Key: "user", Value: instance.ServiceRole},
		pgconninfo.Pair{Key: "password", Value: strings.TrimSpace(string(password))},
		pgconninfo.Pair{Key: "sslmode", Value: "disable"},
	)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connecting to the system database: %w%s", err, hint)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	taskID, err := resumeRestoreTask(ctx, c, int64(x.instance), jobs.LocalResumeNote+actor+": "+x.reason)
	if err != nil {
		return fmt.Errorf("%w%s", err, hint)
	}
	fmt.Fprintf(out, "restore %d: its task %d is pending again; the kingresd that leads runs it from the step that failed\n", x.instance, taskID)
	return nil
}

// windowRefusal refuses to resume a restore that has no task to resume (jobs.WindowOpen), and says what goes on with it. The journal is mirrored to every server.
func windowRefusal(dataDir string, restoreID int64) error {
	j, ok, err := restorestate.ReadJournal(dataDir)
	if err != nil {
		return err
	}
	if !ok || j.RestoreID != restoreID || !jobs.WindowOpen(j) {
		return nil
	}
	return fmt.Errorf("restore %d has not written its task into the restored system database yet (its groups are not all promoted): there is nothing to resume. "+
		"Deal with the cause, then restart kingresd on %s, which ran the restore: it goes on from its journal", restoreID, j.Executor)
}

// restartHint is what an error of the local resume adds when the journal of this server is that of the restore: where the system database has no task of the restore, the way
// on is the kingresd of the executor.
func restartHint(dataDir string, restoreID int64) string {
	j, ok, err := restorestate.ReadJournal(dataDir)
	if err != nil || !ok || j.RestoreID != restoreID || j.Executor == "" {
		return ""
	}
	return fmt.Sprintf(". If the system database does not know the restore yet (from the first promotion until the step 'reconciled' of the journal), restart kingresd on %s, "+
		"which ran the restore: it goes on from its journal", j.Executor)
}

// resumeRestoreTask makes the paused task of the restore pending, with note as its detail until a step says something else. State and detail are one statement: what
// refuses it leaves the reason of the pause.
func resumeRestoreTask(ctx context.Context, c *pgx.Conn, restoreID int64, note string) (int64, error) {
	var taskID int64
	err := c.QueryRow(ctx, `UPDATE kingres_cp.task SET state = 'pending', cancel_requested = false, updated_at = clock_timestamp(), progress = jsonb_set(progress, '{detail}', to_jsonb($2::text))
		WHERE id = (SELECT id FROM kingres_cp.task WHERE kind IN ('backup.restore.cluster', 'backup.restore.instance') AND state = 'paused' AND input->>'restoreId' = $1::text ORDER BY id DESC LIMIT 1)
		AND state = 'paused' RETURNING id`, fmt.Sprint(restoreID), note).Scan(&taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("restore %d has no paused task", restoreID)
	}
	return taskID, err
}
