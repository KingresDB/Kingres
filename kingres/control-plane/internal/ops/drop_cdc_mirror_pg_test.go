// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A database that a mirror of change data capture targets is not dropped, in any state of the mirror (409 mirror_targets_database); the problem names the mirrors; a database
// of no mirror, or one whose mirror was deleted, is dropped as before. Without the guard a draft, ready, stopped, finished or failed mirror stayed in the registry and a database
// made again under the name became its target.
func TestIntegrationDropRefusedWhileAMirrorTargetsTheDatabase(t *testing.T) {
	e := newAdoptEnv(t)
	ctx := context.Background()
	e.sqlMade(t, "mtarget")
	e.sqlMade(t, "free")
	for _, s := range []string{
		`INSERT INTO kingres_cp.cdc_source (name, kind, host, port, database_name, user_name, sslmode, created_by, created_by_oid) VALUES ('s1', 'mysql', 'h', 3306, 'app', 'u', 'verify-full', 't', 1)`,
		`INSERT INTO kingres_cp.cdc_mirror (name, source_id, database_name, state, options, created_by, created_by_oid) SELECT 'm-draft', source_id, 'mtarget', 'draft', '{}', 't', 1 FROM kingres_cp.cdc_source`,
		`INSERT INTO kingres_cp.cdc_mirror (name, source_id, database_name, state, options, created_by, created_by_oid) SELECT 'm-stopped', source_id, 'mtarget', 'stopped', '{}', 't', 1 FROM kingres_cp.cdc_source`,
	} {
		if _, err := e.sys.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	_, err := e.o.PrepareDropDatabase(ctx, "mtarget")
	p := wantCode(t, err, problem.MirrorTargetsDatabase)
	if !strings.Contains(p.Detail, "m-draft, m-stopped") || !strings.Contains(p.Detail, "Stop each mirror") {
		t.Errorf("the problem does not name the mirrors or the way out: %s", p.Detail)
	}
	if _, err := e.o.PrepareDropDatabase(ctx, "free"); err != nil {
		t.Errorf("a database that no mirror targets: %v", err)
	}
	// the step asks again (a mirror made between the request and the step)
	if err := e.o.guardCdcMirrors(ctx, "mtarget"); err == nil {
		t.Error("the second look does not refuse")
	}
	if _, err := e.sys.Exec(ctx, `DELETE FROM kingres_cp.cdc_mirror`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.o.PrepareDropDatabase(ctx, "mtarget"); err != nil {
		t.Errorf("after the mirrors are deleted: %v", err)
	}
}
