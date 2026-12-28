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

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/config"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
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
		return errors.New("this server does not run the primary of the map group: run the command on the server that does")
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
		return fmt.Errorf("connecting to the system database: %w", err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	taskID, err := resumeRestoreTask(ctx, c, int64(x.instance), "resumed on the server by "+actor+": "+x.reason)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "restore %d: its task %d is pending again; the kingresd that leads runs it from the step that failed\n", x.instance, taskID)
	return nil
}

// resumeRestoreTask makes the paused task of the restore pending, with note as its detail until a step says something else.
func resumeRestoreTask(ctx context.Context, c *pgx.Conn, restoreID int64, note string) (int64, error) {
	var taskID int64
	err := c.QueryRow(ctx, `SELECT id FROM kingres_cp.task WHERE kind IN ('backup.restore.cluster', 'backup.restore.instance') AND state = 'paused'
		AND input->>'restoreId' = $1::text ORDER BY id DESC LIMIT 1`, fmt.Sprint(restoreID)).Scan(&taskID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("restore %d has no paused task", restoreID)
	}
	if err != nil {
		return 0, err
	}
	if _, err := c.Exec(ctx, `UPDATE kingres_cp.task SET progress = jsonb_set(progress, '{detail}', to_jsonb($2::text)) WHERE id = $1 AND state = 'paused'`, taskID, note); err != nil {
		return 0, err
	}
	return taskID, task.NewPGStore(c).Resume(ctx, taskID)
}
