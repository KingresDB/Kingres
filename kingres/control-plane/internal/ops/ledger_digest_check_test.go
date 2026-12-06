// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/store"
)

// A digest id below 1 is refused before anything is read, with the existing validation problem (the contract has no other code for it).
func TestVerificationAgainstADigestRefusesAnIdBelowOne(t *testing.T) {
	for _, id := range []int64{0, -3} {
		id := id
		_, err := (&Ops{}).PrepareVerification(context.Background(), "shop", api.LedgerVerifyRequest{Scope: "full", DigestID: &id})
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed {
			t.Errorf("digest id %d: %v", id, err)
		}
	}
}

// The digest check fails a task with its own code, also when other findings of the run are told with it.
func TestDigestFailureKeepsItsCode(t *testing.T) {
	var e error = &digestFailure{msg: "the chain does not match digest 3"}
	wrapped := fmt.Errorf("context: %w", e)
	var c interface{ TaskCode() string }
	if !errors.As(wrapped, &c) || c.TaskCode() != CodeDigestCheck {
		t.Fatalf("code of %v: %v", wrapped, c)
	}
	if CodeDigestCheck != "ledger_digest_check_failed" {
		t.Fatalf("the SQL of the list of runs reads this code: %q", CodeDigestCheck)
	}
}

// A run against a digest shows the digest; one that did not match is failed with a finding that names it, whatever the record of the
// chain says; a run that matched stays passed; a run against none has digestId null.
func TestVerificationRecordShowsTheDigestItWasCheckedAgainst(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	fin := now.Add(time.Second)
	clean := extVerification{id: 4, startedAt: now, finishedAt: &fin, startedBy: "kingresd", state: "clean"}
	three := int64(3)

	v := toVerification("shop", verificationLink{id: 9, extID: 4}, clean, nil)
	if v.DigestID != nil || v.State != "passed" {
		t.Fatalf("no digest: %+v", v)
	}
	v = toVerification("shop", verificationLink{id: 9, extID: 4, digestID: &three}, clean, nil)
	if v.DigestID == nil || *v.DigestID != 3 || v.State != "passed" || len(v.Inconsistencies) != 0 {
		t.Fatalf("matching digest: %+v", v)
	}
	v = toVerification("shop", verificationLink{id: 9, extID: 4, group: 2, digestID: &three, digestFailed: true}, clean, nil)
	if v.DigestID == nil || *v.DigestID != 3 || v.State != "failed" || len(v.Inconsistencies) != 1 {
		t.Fatalf("digest that did not match: %+v", v)
	}
	if in := v.Inconsistencies[0]; in.Kind != "other" || in.ShardGroupID != 2 || in.Detail == "" {
		t.Fatalf("finding: %+v", in)
	}
	// the finding is added to the problems of the chain, not instead of them
	prob := extVerification{id: 5, startedAt: now, finishedAt: &fin, startedBy: "kingresd", state: "problems",
		problems: []byte(`[{"check":"block_hash","object":"block 2","detail":"x"}]`)}
	v = toVerification("shop", verificationLink{id: 10, extID: 5, digestID: &three, digestFailed: true}, prob, nil)
	if v.State != "failed" || len(v.Inconsistencies) != 2 || v.Inconsistencies[0].Kind != "blockHashMismatch" {
		t.Fatalf("chain problems and digest: %+v", v)
	}
	// a run that is still running says running
	run := extVerification{id: 6, startedAt: now, startedBy: "kingresd", state: "running"}
	if v = toVerification("shop", verificationLink{id: 11, extID: 6, digestID: &three, digestFailed: true}, run, nil); v.State != "running" {
		t.Fatalf("running: %+v", v)
	}
}

// A run whose task has not finished is running, whatever the extension has recorded so far: a check that follows can still fail it.
func TestVerificationOfAnUnfinishedTaskIsRunning(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	fin := now.Add(time.Second)
	clean := extVerification{id: 4, startedAt: now, finishedAt: &fin, startedBy: "kingresd", state: "clean"}
	for _, st := range []string{"pending", "running", "paused"} {
		v := toVerification("shop", verificationLink{id: 9, extID: 4, taskState: st}, clean, nil)
		if v.State != "running" || v.FinishedAt != nil {
			t.Errorf("task %s: %+v", st, v)
		}
	}
	for _, st := range []string{"", "done", "failed"} {
		if v := toVerification("shop", verificationLink{id: 9, extID: 4, taskState: st}, clean, nil); v.State != "passed" {
			t.Errorf("task %q: %+v", st, v)
		}
	}
}

type fakeRow struct {
	ok  bool
	err error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*(dest[0].(*bool)) = r.ok
	return nil
}

type fakeExec struct{ row fakeRow }

func (f fakeExec) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (f fakeExec) QueryRow(context.Context, string, ...any) pgx.Row { return f.row }
func (f fakeExec) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("not used")
}

// ledger_verify_digest answering false is a finding; the call failing (for instance 42501, the function is not executable by the role) is an
// error, which fails the task before any record is made, and is never taken for a match.
func TestVerifyDigestDocTellsAFindingFromAnError(t *testing.T) {
	ctx := context.Background()
	if f, err := verifyDigestDoc(ctx, fakeExec{fakeRow{ok: true}}, 3, 7, []byte(`{}`)); f != nil || err != nil {
		t.Errorf("match: %v %v", f, err)
	}
	f, err := verifyDigestDoc(ctx, fakeExec{fakeRow{ok: false}}, 3, 7, []byte(`{}`))
	var df *digestFailure
	if err != nil || !errors.As(f, &df) || !strings.Contains(f.Error(), "does not match digest 3 (height 7)") {
		t.Errorf("mismatch: %v %v", f, err)
	}
	denied := &pgconn.PgError{Code: "42501", Message: "permission denied for function ledger_verify_digest"}
	f, err = verifyDigestDoc(ctx, fakeExec{fakeRow{err: denied}}, 3, 7, []byte(`{}`))
	if f != nil || !errors.Is(err, denied) {
		t.Errorf("call that fails: %v %v", f, err)
	}
}

// The digest is the entry of the chain's own shard group; a digest without one is not covered, never matched; an unknown id is not found.
func TestResolveDigestPicksTheChainOfTheGroup(t *testing.T) {
	ctx := context.Background()
	o := &Ops{LedgerDigestByID: func(_ context.Context, db string, id int64) (api.LedgerDigest, bool, error) {
		if db != "shop" || id != 5 {
			return api.LedgerDigest{}, false, nil
		}
		return api.LedgerDigest{ID: 5, Chains: []api.LedgerDigestChain{
			{ShardGroupID: 0, BlockHeight: 3, Document: []byte(`{"g":0}`)}, {ShardGroupID: 2, BlockHeight: 9, Document: []byte(`{"g":2}`)}}}, true, nil
	}}
	cd, found, covered, err := o.resolveDigest(ctx, nil, "shop", 5, 2)
	if err != nil || !found || !covered || string(cd.doc) != `{"g":2}` || cd.height != 9 || groupList(cd.groups) != "0, 2" {
		t.Errorf("group 2: %+v %v %v %v", cd, found, covered, err)
	}
	if cd, found, covered, _ = o.resolveDigest(ctx, nil, "shop", 5, 1); !found || covered || cd.doc != nil || groupList(cd.groups) != "0, 2" {
		t.Errorf("group 1: %+v %v %v", cd, found, covered)
	}
	if _, found, _, _ = o.resolveDigest(ctx, nil, "shop", 6, 0); found {
		t.Error("an id that is not recorded was found")
	}
	if _, found, _, _ = o.resolveDigest(ctx, nil, "other", 5, 0); found {
		t.Error("the digest of another database was found")
	}
}

// recExec answers ledger_verify_digest with true only for the document it expects, and counts the calls.
type recExec struct {
	want  string
	calls int
	got   []string
}

func (r *recExec) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}
func (r *recExec) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	r.calls++
	doc, _ := args[0].(string)
	r.got = append(r.got, doc)
	return fakeRow{ok: doc == r.want}
}
func (r *recExec) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("not used")
}

// The document that is checked is the one of the entry of the chain's own shard group (not the first entry, not another group's), and an entry without
// a document or a group without an entry is a finding of not covered, with no call of ledger_verify_digest.
func TestCheckAgainstDigestUsesTheEntryOfTheChainsGroup(t *testing.T) {
	digest := api.LedgerDigest{ID: 5, Chains: []api.LedgerDigestChain{
		{ShardGroupID: 0, BlockHeight: 3, Document: []byte(`{"g":0}`)},
		{ShardGroupID: 2, BlockHeight: 9, Document: []byte(`{"g":2}`)},
		{ShardGroupID: 5, BlockHeight: 4, Document: []byte(`{"g":5}`)},
		{ShardGroupID: 7, BlockHeight: 1, Document: nil},
	}}
	o := &Ops{LedgerDigestByID: func(_ context.Context, _ string, id int64) (api.LedgerDigest, bool, error) {
		return digest, id == 5, nil
	}}
	cases := []struct {
		name      string
		id        int64
		group     int32
		wantCalls int
		wantDoc   string
		finding   string // "" for a pass
	}{
		{"group 2", 5, 2, 1, `{"g":2}`, ""},
		{"group 5", 5, 5, 1, `{"g":5}`, ""},
		{"group 0", 5, 0, 1, `{"g":0}`, ""},
		{"group with no entry", 5, 3, 0, "", "holds no usable chain of shard group 3"},
		{"entry with an empty document", 5, 7, 0, "", "holds no usable chain of shard group 7"},
		{"unknown id", 6, 2, 0, "", "no longer recorded"},
	}
	for _, c := range cases {
		x := &recExec{want: c.wantDoc}
		_, finding, err := o.checkAgainstDigestOfGroup(context.Background(), x, "shop", c.id, c.group)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if x.calls != c.wantCalls || (c.wantCalls == 1 && x.got[0] != c.wantDoc) {
			t.Errorf("%s: %d calls with %v, want %d with %s", c.name, x.calls, x.got, c.wantCalls, c.wantDoc)
		}
		switch {
		case c.finding == "" && finding != nil:
			t.Errorf("%s: finding %v", c.name, finding)
		case c.finding != "" && (finding == nil || !strings.Contains(finding.Error(), c.finding)):
			t.Errorf("%s: finding %v, want %q", c.name, finding, c.finding)
		}
	}
}

func TestLedgerDigestWiringIsAllOrNothing(t *testing.T) {
	list := func(context.Context, string, store.Page) (api.LedgerDigestPage, error) {
		return api.LedgerDigestPage{}, nil
	}
	byID := func(context.Context, string, int64) (api.LedgerDigest, bool, error) {
		return api.LedgerDigest{}, false, nil
	}
	for name, o := range map[string]*Ops{"none": {}, "both": {LedgerDigests: list, LedgerDigestByID: byID}} {
		if err := o.CheckLedgerDigestWiring(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, o := range map[string]*Ops{"list only": {LedgerDigests: list}, "by id only": {LedgerDigestByID: byID}} {
		if err := o.CheckLedgerDigestWiring(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
