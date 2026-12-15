// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
)

// A target database that does not exist is a blocker of the preflight (3D000 only); another failure to open it, and a driver without a target session, add nothing.
func TestThePreflightBlocksATargetDatabaseThatDoesNotExist(t *testing.T) {
	m := cdcstore.Mirror{Database: "nowhere"}
	base := func() cdcnative.Report {
		r := cdcnative.Report{Methods: map[string]string{}}
		r.Finish()
		return r
	}
	count := func(r cdcnative.Report) (n int) {
		for _, it := range r.Items {
			if it.ID == cdcnative.ItemTargetMissing && it.Severity == cdcnative.SevBlocker && it.Subject == "nowhere" {
				n++
			}
		}
		return n
	}
	missing := &Driver{Target: func(context.Context, string) (*pgx.Conn, error) {
		return nil, &pgconn.PgError{Code: "3D000", Message: `database "nowhere" does not exist`}
	}}
	r := missing.withTargetCheck(context.Background(), m, base())
	if count(r) != 1 {
		t.Fatalf("a missing target must be one blocker: %+v", r.Items)
	}
	if b, _ := r.Blockers(); b != 1 || r.Digest == base().Digest {
		t.Fatalf("blockers %d, digest must change", b)
	}
	other := &Driver{Target: func(context.Context, string) (*pgx.Conn, error) { return nil, errors.New("connection refused") }}
	if r := other.withTargetCheck(context.Background(), m, base()); count(r) != 0 {
		t.Fatalf("a transient failure is not proof: %+v", r.Items)
	}
	if r := (&Driver{}).withTargetCheck(context.Background(), m, base()); count(r) != 0 {
		t.Fatalf("no target session, no check: %+v", r.Items)
	}
}
