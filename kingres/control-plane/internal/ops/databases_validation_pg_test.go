// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"sort"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A create request with a mistake in its shape and a mistake that only the instance can find (an owner that does not exist, a locale that it does not know) is answered
// with all of them at once; a database that exists is 409 only when nothing else is wrong.
func TestIntegrationCreateDatabaseNamesEveryMistakeAtOnce(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	if _, err := c.Exec(ctx, `CREATE ROLE adm LOGIN CREATEDB`); err != nil {
		t.Fatal(err)
	}
	fields := func(err error) []string {
		t.Helper()
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed {
			t.Fatalf("not a validation problem: %v", err)
		}
		var out []string
		for _, e := range p.Errors {
			out = append(out, e.Field)
		}
		sort.Strings(out)
		return out
	}
	tooMany := 9999
	_, err := o.PrepareCreateDatabase(ctx, "adm", api.DatabaseCreateRequest{
		Name:     "Bad Name",
		General:  &api.DatabaseGeneralInput{Owner: "ghost", LcCollate: "zz_ZZ.nope"},
		Sharding: &api.ShardingInput{Enabled: true, BucketCount: &tooMany},
	})
	got := fields(wrap(err))
	want := []string{"/general/lcCollate", "/general/owner", "/name", "/sharding/bucketCount"}
	if len(got) != len(want) {
		t.Fatalf("fields %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fields %v, want %v", got, want)
		}
	}
	// a name that is taken, with another mistake: the mistake is the answer
	_, err = o.PrepareCreateDatabase(ctx, "adm", api.DatabaseCreateRequest{Name: "postgres", General: &api.DatabaseGeneralInput{Owner: "ghost"}})
	if f := fields(wrap(err)); len(f) < 1 {
		t.Errorf("a protected name and a missing owner: %v", f)
	}
}
