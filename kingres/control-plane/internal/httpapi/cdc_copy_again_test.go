// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type oneSource string

func (s oneSource) GetMirror(context.Context, int64) (cdcstore.Mirror, error) {
	return cdcstore.Mirror{ID: 1, SourceID: 2}, nil
}
func (s oneSource) GetSource(context.Context, int64) (cdcstore.Source, error) {
	return cdcstore.Source{Kind: string(s)}, nil
}

func TestOnlyAPostgresMirrorCopiesATableAgain(t *testing.T) {
	if err := cdcCopyAgainRefusal(context.Background(), oneSource("postgres"), 1); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"mysql", "mariadb", "sqlserver", "oracle", "db2"} {
		var p *problem.Problem
		if err := cdcCopyAgainRefusal(context.Background(), oneSource(kind), 1); !errors.As(err, &p) || p.Code != problem.RunnerUnavailable || !strings.Contains(p.Detail, "new mirror") {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

// Over the records of a real database (skipped without KINGRES_PG_BIN): the answer of the request itself, with no task and no change of the state.
func TestResnapshotOfAMySQLMirrorIsRefusedWithoutATask(t *testing.T) {
	e := newDriverEnv(t, "paused")
	st, b := e.post("resnapshot", `{"confirm":"copy the tables again","acknowledge":[]}`)
	if st != 503 || !strings.Contains(b, `"code":"runner_unavailable"`) || !strings.Contains(b, "new mirror") || e.cdc.started != 0 {
		t.Fatalf("%d %s, %d tasks", st, b, e.cdc.started)
	}
	m, err := e.rec.GetMirror(context.Background(), e.id)
	if err != nil || m.State != "paused" {
		t.Fatalf("%q %v", m.State, err)
	}
}
