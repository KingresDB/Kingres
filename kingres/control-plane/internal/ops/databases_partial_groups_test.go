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
	interval, buckets := 120, 16
	for name, req := range map[string]api.DatabaseCreateRequest{
		"ledger mode only":      {Name: "app", Ledger: &api.LedgerInput{Mode: "optIn"}},
		"ledger interval only":  {Name: "app", Ledger: &api.LedgerInput{DigestIntervalSeconds: &interval}},
		"buckets only":          {Name: "app", Sharding: &api.ShardingInput{BucketCount: &buckets}},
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

// A member that is present with a value below the contract's minimum is refused; it is not read as "left out".
func TestCreateDatabaseRefusesAnExplicitZero(t *testing.T) {
	o := &Ops{}
	zero := 0
	for name, c := range map[string]struct {
		req   api.DatabaseCreateRequest
		field string
	}{
		"bucketCount 0":           {api.DatabaseCreateRequest{Name: "app", Sharding: &api.ShardingInput{BucketCount: &zero}}, "/sharding/bucketCount"},
		"digestIntervalSeconds 0": {api.DatabaseCreateRequest{Name: "app", Ledger: &api.LedgerInput{DigestIntervalSeconds: &zero}}, "/ledger/digestIntervalSeconds"},
	} {
		_, err := o.PrepareCreateDatabase(context.Background(), "tester", c.req)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 1 || p.Errors[0].Field != c.field {
			t.Errorf("%s: %v", name, err)
		}
	}
}
