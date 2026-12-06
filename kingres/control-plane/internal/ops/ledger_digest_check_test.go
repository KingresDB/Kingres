// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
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
