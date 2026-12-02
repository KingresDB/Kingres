// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clonesnap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func storageOver(in ...clonesnap.InstanceStorage) *Ops {
	return &Ops{ServerHost: "s1", storageReportOverride: func(context.Context, string) ([]clonesnap.InstanceStorage, error) { return in, nil }}
}

func inst(id, group int32, free int64) clonesnap.InstanceStorage {
	return clonesnap.InstanceStorage{InstanceID: id, GroupID: group, Role: clonesnap.RolePrimary, DataDirFreeBytes: free}
}

// The space check of a table snapshot (choice 73): the heap of the table with a margin against the free space of the instances that hold the copy. An ordinary table is on the
// map group only; a reference or a distributed table is on every group. A measure of zero is a measure that was not made, and is skipped.
func TestTableDiskFindings(t *testing.T) {
	ctx := context.Background()
	f := tsFacts{Heap: 1000}
	// 1000 and 10 percent: 1100 bytes are needed.
	o := storageOver(inst(11, 0, 1099), inst(12, 1, 50), inst(13, 2, 0))
	ref, _ := o.tableDiskFindings(ctx, "shop", f, tsClassOrdinary)
	if len(ref) != 1 || ref[0].Code != string(problem.InsufficientDisk) || !strings.Contains(ref[0].Detail, "instance 11") || !strings.Contains(ref[0].Detail, "1100") {
		t.Fatalf("an ordinary table checks the map group only: %v", ref)
	}
	ref, warn := o.tableDiskFindings(ctx, "shop", f, tsClassDistributed)
	if len(ref) != 2 || !strings.Contains(ref[0].Detail, "instance 11") || !strings.Contains(ref[1].Detail, "instance 12") {
		t.Fatalf("a distributed table checks every group, and skips an instance that was not measured: %v", ref)
	}
	if len(warn) != 1 || !strings.Contains(warn[0], "cut across its groups") {
		t.Errorf("the warning of the cut: %v", warn)
	}
	if ref, warn = o.tableDiskFindings(ctx, "shop", f, tsClassReference); len(ref) != 2 || len(warn) != 1 || !strings.Contains(warn[0], "every server holds the copy") {
		t.Errorf("a reference table: %v %v", ref, warn)
	}
	if ref, _ = storageOver(inst(11, 0, 1100)).tableDiskFindings(ctx, "shop", f, tsClassOrdinary); len(ref) != 0 {
		t.Errorf("exactly enough is enough: %v", ref)
	}
	if ref, warn = (&Ops{ServerHost: "s1", storageReportOverride: func(context.Context, string) ([]clonesnap.InstanceStorage, error) {
		return nil, errors.New("down")
	}}).tableDiskFindings(ctx, "shop", f, tsClassOrdinary); len(ref) != 0 || len(warn) != 1 || !strings.Contains(warn[0], "could not be checked") {
		// a server that cannot be asked is a warning only when another one answered; nothing at all is nothing to check
		if len(ref) != 0 || len(warn) != 0 {
			t.Errorf("no report at all: %v %v", ref, warn)
		}
	}
}

// What the extension says when the cut fails is what the task is recorded with.
func TestCutError(t *testing.T) {
	for _, tc := range []struct {
		msg   string
		code  problem.Code
		retry bool
	}{
		{"in_doubt_transactions: node 2 holds 1 prepared transaction(s) of the database", problem.InDoubtTransactions, false},
		{"barrier_contended: the barrier of node(s) {3} did not stay up", problem.SourceBusy, true},
		{"node 1 copied 3 rows and reads 4 in the same transaction", problem.Unprocessable, true},
	} {
		err := cutError(&pgconn.PgError{Message: tc.msg})
		var ce *closureError
		if !errors.As(err, &ce) || ce.code != tc.code || ce.retry != tc.retry || !strings.Contains(ce.msg, strings.SplitN(tc.msg, ":", 2)[0]) && tc.code != problem.Unprocessable {
			t.Errorf("%q: %v", tc.msg, err)
		}
	}
	if err := cutError(errors.New("connection reset")); err == nil {
		t.Error("an error that is not the extension's is lost")
	}
}

// The facts decide the class of the plan: the parent of a hash-distributed table is a partitioned table and still a distributed one, and the same table with its bucket partitions
// partitioned again is the user-partitioned class.
func TestTableSnapshotKinds(t *testing.T) {
	d := tsFacts{Exists: true, Kind: "p", Persistence: "p", Class: tsClassDistributed}
	if !d.snapshotKind() || d.clusterUnverified() {
		t.Error("a distributed table is not user-partitioned")
	}
	d.Nested = true
	if !d.clusterUnverified() || d.planClass("public") != tsClassOther {
		t.Error("a nested distributed table is user-partitioned")
	}
	if !(tsFacts{Kind: "p", Class: tsClassOrdinary}).snapshotKind() {
		t.Error("a table that the user partitioned has a snapshot kind (step 14)")
	}
	if !(tsFacts{Kind: "r", Class: tsClassReference}).snapshotKind() {
		t.Error("a reference table has one")
	}
}
