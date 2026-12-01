// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package failover

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// The resume of a paused failover or restore can be refused by any exclusion trigger of the system database, and the refusal is a problem of the operator's
// request, not an internal error: KX001 to KX009, which includes the codes of the later migrations (KX005 and KX007 of the base, KX008 and KX009 of the preload
// tasks).
func TestAResumeRefusedByAnExclusionTriggerIsAnExcludedError(t *testing.T) {
	for _, code := range []string{"KX001", "KX002", "KX003", "KX004", "KX005", "KX006", "KX007", "KX008", "KX009"} {
		for _, kind := range []string{KindFailover, KindRestore} {
			err := resumeExclusion(kind, &pgconn.PgError{Code: code, Detail: "preload.update"})
			var x *task.ExcludedError
			if !errors.As(err, &x) || x.Kind != kind || x.Other != "preload.update" {
				t.Errorf("%s for %s: %v", code, kind, err)
			}
		}
	}
	other := &pgconn.PgError{Code: "23505"}
	if err := resumeExclusion(KindFailover, other); !errors.Is(err, other) {
		t.Errorf("another database error is returned as it is: %v", err)
	}
	if err := resumeExclusion(KindFailover, nil); err != nil {
		t.Errorf("no error stays none: %v", err)
	}
}
