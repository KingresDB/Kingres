// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A settings group of a create request may leave out any member (the command line sends only the members that its flags name): what is left out takes the
// default, it is not a validation failure. Without a managed instance the request stops after its own validation with unsupported_operation, so that code
// is the proof that the groups were accepted.
func TestCreateDatabaseAcceptsPartialSettingGroups(t *testing.T) {
	o := &Ops{}
	for name, req := range map[string]api.DatabaseCreateRequest{
		"ledger mode only":      {Name: "app", Ledger: &api.LedgerInput{Mode: "optIn"}},
		"ledger interval only":  {Name: "app", Ledger: &api.LedgerInput{DigestIntervalSeconds: 120}},
		"buckets only":          {Name: "app", Sharding: &api.ShardingInput{BucketCount: 16}},
		"empty replication":     {Name: "app", Replication: &api.ReplicationInput{}},
		"empty sharding+ledger": {Name: "app", Sharding: &api.ShardingInput{}, Ledger: &api.LedgerInput{}},
	} {
		_, err := o.PrepareCreateDatabase(context.Background(), "tester", req)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.UnsupportedOp {
			t.Errorf("%s: %v, want the request accepted (unsupported_operation without an instance)", name, err)
		}
	}
}
