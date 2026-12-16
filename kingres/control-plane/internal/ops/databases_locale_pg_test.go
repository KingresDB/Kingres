// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package ops

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A create request that names a libc locale the host does not have is refused at once with a validation error on the field, and one that names a locale
// the host has (C and POSIX always exist) is accepted; the probe leaves no collation behind.
func TestIntegrationCreateDatabaseChecksTheLibcLocale(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	if _, err := c.Exec(ctx, `CREATE ROLE app LOGIN`); err != nil {
		t.Fatal(err)
	}

	for _, ok := range []string{"C", "POSIX"} {
		req := api.DatabaseCreateRequest{Name: "okdb", General: &api.DatabaseGeneralInput{Owner: "app", LcCollate: ok, LcCtype: ok}}
		if _, err := o.PrepareCreateDatabase(ctx, "app", req); err != nil {
			t.Fatalf("locale %s: %v", ok, err)
		}
	}

	// A locale the host has is accepted (skipped where the host lacks en_US.utf8, as a plain Ubuntu does).
	if out, err := exec.Command("locale", "-a").Output(); err == nil && slices.Contains(strings.Fields(string(out)), "en_US.utf8") {
		req := api.DatabaseCreateRequest{Name: "usdb", General: &api.DatabaseGeneralInput{Owner: "app", LcCollate: "en_US.UTF-8", LcCtype: "en_US.UTF-8"}}
		if _, err := o.PrepareCreateDatabase(ctx, "app", req); err != nil {
			t.Fatalf("en_US.UTF-8 exists on this host: %v", err)
		}
	} else {
		t.Log("the host has no en_US.utf8: the positive case is skipped")
	}

	req := api.DatabaseCreateRequest{Name: "baddb", General: &api.DatabaseGeneralInput{Owner: "app", LcCollate: "xx_XX.utf8", LcCtype: "C"}}
	_, err := o.PrepareCreateDatabase(ctx, "app", req)
	var pr *problem.Problem
	if !errors.As(err, &pr) || len(pr.Errors) != 1 || pr.Errors[0].Field != "/general/lcCollate" {
		t.Fatalf("a missing collate locale: got %v, want one validation error on /general/lcCollate", err)
	}
	req.General.LcCollate, req.General.LcCtype = "C", "yy_YY.utf8"
	if _, err = o.PrepareCreateDatabase(ctx, "app", req); !errors.As(err, &pr) || len(pr.Errors) != 1 || pr.Errors[0].Field != "/general/lcCtype" {
		t.Fatalf("a missing ctype locale: got %v, want one validation error on /general/lcCtype", err)
	}

	var n int
	if err := c.QueryRow(ctx, `SELECT count(*) FROM pg_collation WHERE collname = 'kingres_locale_probe'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the probe left %d collations (%v)", n, err)
	}
}

// An encoding that PostgreSQL does not know, or that only clients use, is refused at the request with a validation error on the field, not accepted and
// failed later in the task.
func TestIntegrationCreateDatabaseChecksTheEncoding(t *testing.T) {
	o, in := pgOps(t)
	ctx := context.Background()
	c := in.Connect(t, "postgres")
	if _, err := c.Exec(ctx, `CREATE ROLE app LOGIN`); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"NOPE", "SJIS"} {
		req := api.DatabaseCreateRequest{Name: "baddb", General: &api.DatabaseGeneralInput{Owner: "app", Encoding: bad}}
		_, err := o.PrepareCreateDatabase(ctx, "app", req)
		var pr *problem.Problem
		if !errors.As(err, &pr) || len(pr.Errors) != 1 || pr.Errors[0].Field != "/general/encoding" {
			t.Fatalf("encoding %s: got %v, want one validation error on /general/encoding", bad, err)
		}
	}
	req := api.DatabaseCreateRequest{Name: "okdb", General: &api.DatabaseGeneralInput{Owner: "app", Encoding: "LATIN1"}}
	if _, err := o.PrepareCreateDatabase(ctx, "app", req); err != nil {
		t.Fatalf("LATIN1: %v", err)
	}
}
