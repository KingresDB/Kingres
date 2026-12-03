// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"testing"
	"time"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

// opLogins is the number of sign-ins of the operator's account that the fake kingresd has seen.
func (l *live) opLogins() int { return l.f.Logins[formation.OperatorUser] }

func (l *live) scaleTo(n int) {
	l.t.Helper()
	kc := l.get()
	kc.Spec.Servers = int32(n)
	if err := l.c.Update(context.Background(), kc); err != nil {
		l.t.Fatal(err)
	}
}

// A scale-up that takes many passes (the new pod is not ready) signs in once, not once a pass.
func TestAScaleUpThatTakesManyPassesSignsInOnce(t *testing.T) {
	l := formedCluster(t, 3, nil)
	before := l.opLogins()
	l.scaleTo(4)
	l.pods(4, true)
	// The pod of the new server is young and its pins differ: every pass signs in (or uses its
	// session), looks at the pod, and waits.
	l.f.Pins["kdb-3.kingres-hl.db.svc"] = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	l.f.PodAge = map[string]time.Duration{"kdb-3": 15 * time.Second}
	for i := 0; i < 12; i++ {
		l.reconcile()
	}
	if got := l.opLogins() - before; got > 1 {
		t.Errorf("%d sign-ins of the operator's account in 12 passes of one scale-up: a session was made every pass", got)
	}
}

// A 429 holds the sign-in for the wait that the server named: no request is made before it,
// one is made after it, and the cluster is not left Blocked.
func TestA429HoldsTheSignInForTheWaitThatTheServerNamed(t *testing.T) {
	now := fixedNow
	l := formedCluster(t, 3, nil)
	l.r.Now = func() time.Time { return now }
	l.r.forgetTokens(l.get())                       // every session is gone: the next pass must sign in
	l.f.LimitLogins, l.f.RetryAfterSeconds = 3, 120 // every one of the three servers limits the login
	before := l.opLogins()
	for i := 0; i < 8; i++ {
		l.reconcile()
	}
	if got := l.opLogins() - before; got != 3 {
		t.Fatalf("%d sign-ins in 8 passes inside a wait of 120 s (want exactly the three that were refused)", got)
	}
	if l.get().Status.Phase == v1.PhaseBlocked {
		t.Errorf("a limit on logins made the cluster Blocked")
	}
	// 60 s later the wait is not over: still no request.
	now = now.Add(60 * time.Second)
	l.reconcile()
	if got := l.opLogins() - before; got != 3 {
		t.Errorf("a sign-in was tried before Retry-After: %d", got)
	}
	// After the wait one request is made and it works.
	now = now.Add(61 * time.Second)
	l.reconcile()
	if got := l.opLogins() - before; got != 4 {
		t.Errorf("no sign-in after the wait: %d", got)
	}
	l.until(4, func(kc *v1.KingresCluster) bool { return kc.Status.Phase == v1.PhaseReady })
}

// A 429 without Retry-After holds for ten seconds; a very long one is cut to five minutes.
func TestTheHoldAfterA429HasADefaultAndABound(t *testing.T) {
	for _, c := range []struct {
		retry int
		want  time.Duration
	}{{0, defaultLoginWait}, {99999, maxLoginWait}, {45, 45 * time.Second}} {
		l := formedCluster(t, 3, nil)
		now := fixedNow
		l.r.Now = func() time.Time { return now }
		l.r.forgetTokens(l.get())
		l.f.LimitLogins, l.f.RetryAfterSeconds = 1, c.retry
		l.reconcile()
		kc := l.get()
		id0 := v1.ServerID(kc.Name, 0, kc.Namespace)
		got := l.r.loginWait(kc, id0)
		if got != c.want {
			t.Errorf("Retry-After %d: held for %s, want %s", c.retry, got, c.want)
		}
	}
}

// After a limit the operator never reaches for the administrator's Secret: the scale-up says
// NoSession, sends nothing to the new server, and goes on when the limit is over.
func TestAScaleUpUnderALimitSaysNoSessionAndNeverUsesTheAdministrator(t *testing.T) {
	now := fixedNow
	l := formedCluster(t, 3, nil)
	l.r.Now = func() time.Time { return now }
	admin := l.f.Logins["root_admin"]
	l.scaleTo(4)
	l.pods(4, true)
	l.r.forgetTokens(l.get())
	l.f.LimitLogins, l.f.RetryAfterSeconds = 1, 30
	for i := 0; i < 4; i++ {
		l.reconcile()
	}
	if l.f.Logins["root_admin"] != admin {
		t.Errorf("the administrator signed in")
	}
	if len(l.f.Catalog) != 3 {
		t.Errorf("a server joined without a session")
	}
	now = now.Add(time.Minute)
	l.until(10, func(*v1.KingresCluster) bool { return len(l.f.Catalog) == 4 })
}

// A kept session is replaced before it expires, not after the server refused it.
func TestAKeptSessionIsReplacedBeforeItExpires(t *testing.T) {
	l := formedCluster(t, 3, nil)
	now := fixedNow
	l.r.Now = func() time.Time { return now }
	kc := l.get()
	id0 := v1.ServerID(kc.Name, 0, kc.Namespace)
	l.r.setTokenUntil(kc, id0, "tok", now.Add(10*time.Minute))
	if got := l.r.token(kc, id0); got != "tok" {
		t.Fatalf("a fresh session is not kept: %q", got)
	}
	now = now.Add(9*time.Minute + 30*time.Second) // inside the last minute
	if got := l.r.token(kc, id0); got != "" {
		t.Errorf("a session in the last minute of its life is still used: %q", got)
	}
}

// A 401 on a call of the run drops every kept session, so the next pass signs in again.
func TestA401OnTheRunDropsTheKeptSessions(t *testing.T) {
	l := formedCluster(t, 3, nil)
	kc := l.get()
	id0 := v1.ServerID(kc.Name, 0, kc.Namespace)
	l.r.setToken(kc, id0, "stale")
	l.r.afterRun(kc, &formation.FakeAPIError{Status: 401})
	if got := l.r.token(kc, id0); got != "" {
		t.Errorf("session kept after a 401: %q", got)
	}
}
