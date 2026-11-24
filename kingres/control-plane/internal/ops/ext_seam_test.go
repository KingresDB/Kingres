// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The SQLSTATEs of the class KE that kingres_shard raises (phase 15) are the problem codes that the tasks record.
func TestKeProblemMapsTheSQLStatesOfTheShardingExtension(t *testing.T) {
	cases := []struct {
		state string
		want  problem.Code
	}{
		{"KE001", problem.ExtensionNotListed},
		{"KE002", problem.ExtensionRefused},
		{"KE003", problem.ExtensionVersionMismatch},
		{"KE004", problem.ServerRequirementMissing},
		{"KE005", problem.ServerRequirementMissing},
		{"KE006", problem.FeatureLocked},
		{"KE007", problem.FeatureLocked},
		{"KE008", problem.ExtensionHasDependents},
	}
	for _, c := range cases {
		err := keProblem(fmt.Errorf("step: %w", &pgconn.PgError{Code: c.state, Message: "extension x is not listed", Detail: "public.t"}))
		var ee *extError
		if !errors.As(err, &ee) {
			t.Fatalf("%s: %T %v", c.state, err, err)
		}
		if ee.code != c.want {
			t.Errorf("%s: code %s, want %s", c.state, ee.code, c.want)
		}
		if !strings.Contains(ee.msg, "SQLSTATE "+c.state) || !strings.Contains(ee.msg, "public.t") {
			t.Errorf("%s: message %q names neither the SQLSTATE nor the detail", c.state, ee.msg)
		}
		if ee.TaskCode() != string(c.want) {
			t.Errorf("%s: the task records %q", c.state, ee.TaskCode())
		}
	}
	for _, other := range []error{nil, errors.New("plain"), &pgconn.PgError{Code: "42501", Message: "denied"}, &pgconn.PgError{Code: "KS001", Message: "stale map"}, &pgconn.PgError{Code: "KE009", Message: "unknown"}} {
		if got := keProblem(other); got != other { //nolint:errorlint // identity is the point: the error is returned untouched
			t.Errorf("%v became %v", other, got)
		}
	}
}
