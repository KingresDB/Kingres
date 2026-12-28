// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst_test

import (
	"context"
	"os/user"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/engine"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// An instance that became a copy (the old primary, rebuilt and promoted again) is restored from a base backup taken while it was an original: the restored directory has
// no rule that lets kingresd in by peer authentication, which is how kingresd reaches a copy, and the restore must write it before it starts the instance.
func TestARestoreIntoACopyFromABackupOfAnOriginal(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	ref, point, _, _, _, _ := r.fill()
	if _, err := user.Current(); err != nil {
		t.Skip(err)
	}
	r.stop()
	if err := r.in.Manager.WriteRole(1, instance.Role{Group: 0, Role: instance.RolePrimary, Origin: instance.OriginCopy}); err != nil {
		t.Fatal(err)
	}
	sock, err := r.in.Manager.SocketDir(1)
	if err != nil {
		t.Fatal(err)
	}
	// the way kingresd reaches a copy: its socket, without a password
	r.host.Dial = func(ctx context.Context, _ int) (*pgx.Conn, error) {
		return pgx.Connect(ctx, "host="+sock+" port="+strconv.Itoa(r.in.Port)+" user="+instance.ServiceRole+" dbname=postgres sslmode=disable")
	}
	r.rs.AuthWait = 5 * time.Second
	p := r.params(ref, engine.RecoveryTarget{Kind: engine.TargetName, Value: "rp1", Timeline: 1}, point)
	p.PausedTimeout = time.Minute
	if err := r.rs.Prepare(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := r.rs.Swap(ctx, p, r.lin.Ref()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.StartPaused(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := r.rs.Promote(ctx, p); err != nil {
		t.Fatal(err)
	}

	// a login that stays refused ends the wait with its cause, long before the wait for the target would
	r.host.Dial = func(context.Context, int) (*pgx.Conn, error) {
		return nil, &pgconn.PgError{Severity: "FATAL", Code: "28P01", Message: "password authentication failed"}
	}
	r.rs.AuthWait, p.PausedTimeout = time.Second, 10*time.Minute
	began := time.Now()
	if _, err := r.rs.WaitPausedForTest(ctx, 1, point, p.PausedTimeout); err == nil || !strings.Contains(err.Error(), "refuses the login") || time.Since(began) > 2*time.Minute {
		t.Fatalf("a refused login: %v", err)
	}
}
