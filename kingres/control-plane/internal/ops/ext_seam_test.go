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
		if ee.state != c.state || ee.callError().SQLState != c.state || !strings.Contains(ee.msg, "public.t") || strings.Contains(ee.msg, "SQLSTATE") {
			t.Errorf("%s: the state %q is carried in its field and the message %q names the detail and not the state", c.state, ee.state, ee.msg)
		}
		if ee.TaskCode() != string(c.want) {
			t.Errorf("%s: the task records %q", c.state, ee.TaskCode())
		}
	}
	// the errors of the extension functions that are not of the class KE (kingres_shard 0.10)
	calls := []struct {
		name   string
		pe     pgconn.PgError
		want   problem.Code
		status int
		note   string
	}{
		{"the feature lock timeout", pgconn.PgError{Code: "55P03", Message: "could not get the feature lock of this database within 30000 ms", Detail: "An extension is being switched on"}, problem.Conflict, 409, "retry"},
		{"the isolation level", pgconn.PgError{Code: "25001", Message: "this action must run in a READ COMMITTED transaction"}, problem.ServerRequirementMissing, 409, "READ COMMITTED"},
		{"the caller check of the apply", pgconn.PgError{Code: "42501", Message: "permission denied for function internal_ext_apply"}, problem.Forbidden, 403, "internal_ext_apply"},
		{"the caller check of the lock", pgconn.PgError{Code: "42501", Message: "permission denied for function internal_feature_lock"}, problem.Forbidden, 403, "internal_feature_lock"},
		{"a repeat for superusers", pgconn.PgError{Code: "42501", Message: "permission denied: making the other nodes follow an extension that exists here is for superusers"}, problem.Forbidden, 403, "superusers"},
	}
	for _, c := range calls {
		pe := c.pe
		err := keProblem(fmt.Errorf("step: %w", &pe))
		var ee *extError
		if !errors.As(err, &ee) {
			t.Fatalf("%s: %T %v", c.name, err, err)
		}
		if ee.code != c.want || ee.callError().Status != c.status || !strings.Contains(ee.msg, c.note) || ee.state != pe.Code || strings.Contains(ee.msg, "SQLSTATE") {
			t.Errorf("%s: code %s status %d message %q", c.name, ee.code, ee.callError().Status, ee.msg)
		}
	}
	for _, other := range []error{nil, errors.New("plain"), &pgconn.PgError{Code: "42501", Message: "denied"}, &pgconn.PgError{Code: "42501", Message: "permission denied for table t"}, &pgconn.PgError{Code: "55P03", Message: "could not obtain lock on relation"}, &pgconn.PgError{Code: "25001", Message: "cannot run inside a transaction block"}, &pgconn.PgError{Code: "KS001", Message: "stale map"}, &pgconn.PgError{Code: "KE009", Message: "unknown"}} {
		if got := keProblem(other); got != other { //nolint:errorlint // identity is the point: the error is returned untouched
			t.Errorf("%v became %v", other, got)
		}
	}
}
