// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

func goodRequest() Request {
	return Request{
		TargetVersion: "0.3.1",
		ImageDigest:   digest,
		Revision:      2,
		Confirmations: Confirmations{BackupConfirmed: true, AcceptedOutages: []string{"g1"}, AcceptVisibilityGap: true, TypedVersion: "0.3.1"},
		ApprovedBy:    "alice",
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
		{"outage", func(r *Request) { r.Confirmations.AcceptedOutages = nil }, "outage"},
		{"visibility gap", func(r *Request) { r.Confirmations.AcceptVisibilityGap = false }, "visibility"},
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
	if m := MissingConfirmations(Request{TargetVersion: "0.3.1"}); len(m) != 6 {
		t.Errorf("empty approval: %d problems, want 6: %v", len(m), m)
	}
}

func TestUnsupportedDriver(t *testing.T) {
	var d Driver = Unsupported{}
	if ok, err := d.Supported(context.Background()); ok || err != nil {
		t.Errorf("Supported = %v, %v", ok, err)
	}
	if _, err := d.Start(context.Background(), goodRequest()); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Start: %v", err)
	}
	if _, err := d.Preflight(context.Background(), goodRequest()); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Preflight: %v", err)
	}
	if _, err := d.Status(context.Background(), "x"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("Status: %v", err)
	}
}

// The guard of design 15.2 step 5: every condition on its own refuses.
func TestMayDeletePod(t *testing.T) {
	run := Run{Phase: PhaseRunning, AwaitingServer: "kdb-1.kingres-hl.db.svc", Attempt: 2, ExpectedRevision: "rev-new"}
	seen := Seen{Server: "kdb-1.kingres-hl.db.svc", Attempt: 2, ExpectedRevision: "rev-new", PodUID: "uid-1"}
	pod := PodRef{Name: "kdb-1", UID: "uid-1", RevisionHash: "rev-old"}
	if ok, why := MayDeletePod(run, seen, pod, "rev-new"); !ok {
		t.Fatalf("the good case is refused: %s", why)
	}
	cases := []struct {
		name string
		mut  func(*Run, *Seen, *PodRef, *string)
	}{
		{"paused", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.Phase = PhasePaused }},
		{"cancelled", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.Phase = PhaseCancelled }},
		{"failed", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.Phase = PhaseFailed }},
		{"done", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.Phase = PhaseDone }},
		{"no awaited server", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.AwaitingServer = "" }},
		{"another server awaited now", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.AwaitingServer = "kdb-2.kingres-hl.db.svc" }},
		{"the pod is another one", func(_ *Run, _ *Seen, p *PodRef, _ *string) { p.Name = "kdb-2" }},
		{"a pod whose name is a prefix of the server's", func(_ *Run, _ *Seen, p *PodRef, _ *string) { p.Name = "kdb-" }},
		{"the attempt changed", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.Attempt = 3 }},
		{"the expected revision changed", func(r *Run, _ *Seen, _ *PodRef, _ *string) { r.ExpectedRevision = "rev-newer" }},
		{"the StatefulSet has no revision", func(_ *Run, _ *Seen, _ *PodRef, u *string) { *u = "" }},
		{"the StatefulSet revision differs from the run's", func(_ *Run, _ *Seen, _ *PodRef, u *string) { *u = "rev-other" }},
		{"the pod's UID changed", func(_ *Run, _ *Seen, p *PodRef, _ *string) { p.UID = "uid-2" }},
		{"no UID", func(_ *Run, s *Seen, p *PodRef, _ *string) { p.UID, s.PodUID = "", "" }},
		{"already terminating", func(_ *Run, _ *Seen, p *PodRef, _ *string) { p.Terminating = true }},
		{"already on the new revision (a second delete)", func(_ *Run, _ *Seen, p *PodRef, _ *string) { p.RevisionHash = "rev-new" }},
	}
	for _, c := range cases {
		r, s, p, u := run, seen, pod, "rev-new"
		c.mut(&r, &s, &p, &u)
		if ok, why := MayDeletePod(r, s, p, u); ok || why == "" {
			t.Errorf("%s: the delete is allowed", c.name)
		}
	}
}

func TestFakeRecordsTheRequestUnchanged(t *testing.T) {
	f := &Fake{SupportedAnswer: true}
	req := goodRequest()
	if _, err := f.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if len(f.Started) != 1 || f.Started[0].Confirmations.TypedVersion != "0.3.1" || f.Started[0].ApprovedBy != "alice" {
		t.Errorf("the request was changed: %+v", f.Started)
	}
}
