// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"encoding/json"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func problemOf(t *testing.T, err error) *problem.Problem {
	t.Helper()
	p, ok := err.(*problem.Problem)
	if !ok {
		t.Fatalf("not a problem: %T %v", err, err)
	}
	return p
}

// The start answer: a stale digest is 409, a blocker is 422 preflight_failed carrying the blockers and every open acknowledgement together, an open acknowledgement alone is 422
// ack_required naming each item, a given acknowledgement (by the request or the options) lets the start through.
func TestStartAnswer(t *testing.T) {
	ack := cdcnative.Item{ID: cdcnative.ItemNoKey, Severity: cdcnative.SevAcknowledge, Subject: "public.t", Text: "no key"}
	blk := cdcnative.Item{ID: cdcnative.ItemWALLevel, Severity: cdcnative.SevBlocker, Text: "wal_level"}
	code := cdcnative.AckCode(ack.ID, ack.Subject)
	req := func(digest string, acks ...string) TaskInput {
		l := []any{}
		for _, a := range acks {
			l = append(l, a)
		}
		return TaskInput{Request: map[string]any{"preflightDigest": digest, "acknowledge": l}}
	}

	if err := startAnswer(cdcnative.Report{Digest: "d1"}, req("d1"), map[string]bool{}); err != nil {
		t.Errorf("clean report: %v", err)
	}
	p := problemOf(t, startAnswer(cdcnative.Report{Digest: "d1"}, req("d0"), map[string]bool{}))
	if p.Status != 409 || p.Code != problem.PreflightStale {
		t.Errorf("stale: %d %s", p.Status, p.Code)
	}
	// a stale digest is answered before anything else, even with a blocker
	p = problemOf(t, startAnswer(cdcnative.Report{Digest: "d1", Items: []cdcnative.Item{blk}}, req("d0"), map[string]bool{}))
	if p.Status != 409 {
		t.Errorf("stale with blocker: %d", p.Status)
	}

	rep := cdcnative.Report{Digest: "d1", Items: []cdcnative.Item{blk, ack}}
	p = problemOf(t, startAnswer(rep, req("d1"), map[string]bool{}))
	b, _ := json.Marshal(p)
	if p.Status != 422 || p.Code != problem.PreflightFailed || len(p.Errors) != 1 || p.Errors[0].Field != "/acknowledge" || p.Errors[0].Code != "ack_required" {
		t.Errorf("blocker and open ack: %s", b)
	}
	var out struct {
		Blockers []map[string]string `json:"blockers"`
	}
	if json.Unmarshal(b, &out) != nil || len(out.Blockers) != 1 || out.Blockers[0]["id"] != cdcnative.ItemWALLevel {
		t.Errorf("blockers: %s", b)
	}
	// the acknowledgement given does not remove the blocker
	p = problemOf(t, startAnswer(rep, req("d1", code), map[string]bool{}))
	if p.Code != problem.PreflightFailed || len(p.Errors) != 0 {
		t.Errorf("blocker with the ack given: %s %v", p.Code, p.Errors)
	}

	rep = cdcnative.Report{Digest: "d1", Items: []cdcnative.Item{ack}}
	p = problemOf(t, startAnswer(rep, req("d1"), map[string]bool{}))
	if p.Status != 422 || p.Code != problem.AckRequired || len(p.Errors) != 1 {
		t.Errorf("open ack: %d %s %v", p.Status, p.Code, p.Errors)
	}
	if err := startAnswer(rep, req("d1", code), map[string]bool{}); err != nil {
		t.Errorf("ack in the request: %v", err)
	}
	if err := startAnswer(rep, req("d1"), map[string]bool{code: true}); err != nil {
		t.Errorf("ack in the options: %v", err)
	}
	// a note item asks for nothing
	if err := startAnswer(cdcnative.Report{Digest: "d1", Items: []cdcnative.Item{{ID: "x", Severity: cdcnative.SevNote}}}, req("d1"), nil); err != nil {
		t.Errorf("note: %v", err)
	}
}
