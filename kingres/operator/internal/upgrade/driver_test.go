// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

func goodRequest() Request {
	return Request{
		TargetVersion: "0.3.1",
		ImageDigest:   digest,
		Revision:      2,
		Confirmations: Confirmations{BackupConfirmed: true, AcceptedOutages: []string{"1"}, AcceptVisibilityGap: true, TypedVersion: "0.3.1"},
		ApprovedBy:    "kubectl-edit",
	}
}

// T35: an approval with a missing confirmation is not started and says which.
func TestMissingConfirmations(t *testing.T) {
	if m := MissingConfirmations(goodRequest()); len(m) != 0 {
		t.Fatalf("a full approval is refused: %v", m)
	}
	cases := []struct {
		name string
		mut  func(*Request)
		want string
	}{
		{"backup", func(r *Request) { r.Confirmations.BackupConfirmed = false }, "backup"},
		{"typed version empty", func(r *Request) { r.Confirmations.TypedVersion = "" }, "typed"},
		{"typed version differs", func(r *Request) { r.Confirmations.TypedVersion = "0.3.2" }, "typed"},
		{"no digest", func(r *Request) { r.ImageDigest = "" }, "digest"},
		{"a tag as the digest", func(r *Request) { r.ImageDigest = "0.3.1-pg18" }, "digest"},
		{"short digest", func(r *Request) { r.ImageDigest = "sha256:abc" }, "digest"},
		{"nobody approved", func(r *Request) { r.ApprovedBy = "" }, "user"},
	}
	for _, c := range cases {
		r := goodRequest()
		c.mut(&r)
		m := MissingConfirmations(r)
		if len(m) != 1 || !strings.Contains(m[0], c.want) {
			t.Errorf("%s: %v, want one problem about %q", c.name, m, c.want)
		}
	}
	// Every confirmation missing: all are named.
	if m := MissingConfirmations(Request{TargetVersion: "0.3.1"}); len(m) != 4 {
		t.Errorf("empty approval: %d problems, want 4: %v", len(m), m)
	}
}

// The outage of a group and the gap of visibility are asked for by the preflight, not by the operator's own rule.
func TestThePreflightSaysWhatTheApprovalLacks(t *testing.T) {
	pf := Preflight{GroupsWithoutStandby: []int64{2, 3}, VisibilityDatabases: []string{"sales", "audit"}}
	got := pf.Needs(Confirmations{})
	if len(got) != 2 || !strings.Contains(got[0], "2, 3") || !strings.Contains(got[1], "audit, sales") {
		t.Errorf("%v", got)
	}
	if got := pf.Needs(Confirmations{AcceptedOutages: []string{"2"}, AcceptVisibilityGap: true}); len(got) != 1 || !strings.Contains(got[0], "3") || strings.Contains(got[0], "2,") {
		t.Errorf("one group still lacks: %v", got)
	}
	if got := pf.Needs(Confirmations{AcceptedOutages: []string{"2", "3"}, AcceptVisibilityGap: true}); len(got) != 0 {
		t.Errorf("everything accepted: %v", got)
	}
	if got := (Preflight{}).Needs(Confirmations{}); len(got) != 0 {
		t.Errorf("nothing to accept: %v", got)
	}
	if _, err := (Confirmations{AcceptedOutages: []string{"g1"}}).OutageGroups(); err == nil {
		t.Error("a group that is not a number was accepted")
	}
	if gs, err := (Confirmations{AcceptedOutages: []string{" 4 "}}).OutageGroups(); err != nil || len(gs) != 1 || gs[0] != 4 {
		t.Errorf("%v %v", gs, err)
	}
	bl := Preflight{Checks: []Check{{"P1", "ok", ""}, {"P4", "blocked", "newer"}, {"P9", "warning", "w"}}}.Blocked()
	if len(bl) != 1 || bl[0] != "P4: newer" {
		t.Errorf("%v", bl)
	}
}

func TestUnsupportedDriver(t *testing.T) {
	var d Driver = Unsupported{}
	if c, err := d.Capability(context.Background()); c.Offered || err != nil || c.Reason == "" {
		t.Errorf("Capability = %+v, %v", c, err)
	}
	if _, err := d.Start(context.Background(), goodRequest()); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Start: %v", err)
	}
	if _, err := d.Preflight(context.Background(), "0.3.1"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Preflight: %v", err)
	}
	if _, err := d.Run(context.Background(), 1); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Run: %v", err)
	}
}

var since = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

// The guard of design 6.3: every condition on its own refuses.
func TestMayDeletePod(t *testing.T) {
	good := func() Decision {
		return Decision{
			Run:      Run{Phase: PhaseRunning, Awaiting: &Awaiting{Server: "kdb-1.kingres-hl.db.svc", Since: since}},
			Seen:     Seen{Server: "kdb-1.kingres-hl.db.svc", Since: since, PodUID: "uid-1"},
			Pod:      PodRef{Name: "kdb-1", UID: "uid-1", RevisionHash: "rev-old"},
			Released: "rev-new", UpdateRevision: "rev-new", OthersReady: true,
		}
	}
	if ok, why := MayDeletePod(good()); !ok {
		t.Fatalf("the good case is refused: %s", why)
	}
	cases := []struct {
		name string
		mut  func(*Decision)
	}{
		{"paused", func(d *Decision) { d.Run.Phase = PhasePaused }},
		{"cancelled", func(d *Decision) { d.Run.Phase = PhaseCancelled }},
		{"failed", func(d *Decision) { d.Run.Phase = PhaseFailed }},
		{"done", func(d *Decision) { d.Run.Phase = PhaseDone }},
		{"no awaited server", func(d *Decision) { d.Run.Awaiting = nil }},
		{"an empty awaited server", func(d *Decision) { d.Run.Awaiting = &Awaiting{Since: since} }},
		{"another server awaited now", func(d *Decision) { d.Run.Awaiting.Server = "kdb-2.kingres-hl.db.svc" }},
		{"the pod is another one", func(d *Decision) { d.Pod.Name = "kdb-2" }},
		{"a pod whose name is a prefix of the server's", func(d *Decision) { d.Pod.Name = "kdb-" }},
		{"the wait is another one (a pause and a resume)", func(d *Decision) { d.Run.Awaiting.Since = since.Add(time.Minute) }},
		{"the template was not released", func(d *Decision) { d.Released = "" }},
		{"the StatefulSet revision is not the released one", func(d *Decision) { d.UpdateRevision = "rev-other" }},
		{"the pod's UID changed", func(d *Decision) { d.Pod.UID = "uid-2" }},
		{"no UID", func(d *Decision) { d.Pod.UID, d.Seen.PodUID = "", "" }},
		{"already terminating", func(d *Decision) { d.Pod.Terminating = true }},
		{"already on the new revision (a second delete)", func(d *Decision) { d.Pod.RevisionHash = "rev-new" }},
		{"another pod is not Ready", func(d *Decision) { d.OthersReady = false }},
	}
	for _, c := range cases {
		d := good()
		c.mut(&d)
		if ok, why := MayDeletePod(d); ok || why == "" {
			t.Errorf("%s: the delete is allowed", c.name)
		}
	}
}

func TestPodOfServer(t *testing.T) {
	if n, ok := PodOfServer("kdb-2.kingres-hl.db.svc"); !ok || n != "kdb-2" {
		t.Errorf("%q %v", n, ok)
	}
	for _, bad := range []string{"", "kdb-2", ".x", "kdb-2."} {
		if _, ok := PodOfServer(bad); ok {
			t.Errorf("%q", bad)
		}
	}
}

func TestFakeRecordsTheRequestUnchanged(t *testing.T) {
	f := &Fake{}
	req := goodRequest()
	if _, err := f.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(f.Started) != 1 || f.Started[0].Confirmations.TypedVersion != "0.3.1" || f.Started[0].ApprovedBy != "kubectl-edit" {
		t.Errorf("the request was changed: %+v", f.Started)
	}
	if id, target, _ := f.CurrentRun(context.Background()); id != 7 || target != "0.3.1" {
		t.Errorf("%d %s", id, target)
	}
}
