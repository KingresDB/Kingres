// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

// rotating makes a formed cluster whose Secret of the operator's account is the one the
// fake cluster reads (the real client), with the password the fake knows.
func rotating(t *testing.T) *live {
	t.Helper()
	l := newLive(t, 3, 5, nil)
	l.pods(3, true)
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kdb-operator", Namespace: "db"},
		Data: map[string][]byte{"password": []byte("operator-password-1")}}
	if err := l.c.Create(context.Background(), sec); err != nil {
		t.Fatal(err)
	}
	l.f.SecretFunc = func(name string) (map[string][]byte, bool) {
		if name != "kdb-operator" {
			return nil, false
		}
		var s corev1.Secret
		if err := l.c.Get(context.Background(), l.key2(name), &s); err != nil {
			return nil, false
		}
		return s.Data, true
	}
	l.until(12, formed)
	l.until(3, func(kc *v1.KingresCluster) bool {
		return len(kc.Status.Servers) == 3 && kc.Status.Servers[0].State != ""
	})
	return l
}

func (l *live) rotate(n int64) {
	l.t.Helper()
	kc := l.get()
	kc.Spec.Auth.RotateOperatorPassword = n
	if err := l.c.Update(context.Background(), kc); err != nil {
		l.t.Fatal(err)
	}
}

func (l *live) opSecret() map[string]string {
	l.t.Helper()
	var s corev1.Secret
	l.mustGet("kdb-operator", &s)
	out := map[string]string{}
	for k, v := range s.Data {
		out[k] = string(v)
	}
	return out
}

func TestRotationOfTheOperatorsPassword(t *testing.T) {
	l := rotating(t)
	rec := record.NewFakeRecorder(10)
	l.r.Recorder = rec
	l.rotate(1)
	l.reconcile()
	sec := l.opSecret()
	if sec["password"] == "operator-password-1" || sec["password"] != l.f.OperatorPassword || len(sec["password"]) < 32 {
		t.Fatalf("secret %v, cluster %q", sec, l.f.OperatorPassword)
	}
	if _, has := sec["previous"]; has {
		t.Errorf("the old password stays after every server accepted the new one: %v", sec)
	}
	if _, has := sec["next"]; has {
		t.Errorf("the second key stays")
	}
	if got := l.get().Status.OperatorPasswordRotation; got != 1 {
		t.Errorf("rotation %d", got)
	}
	// The operator still signs in with the new password, and Ready is still reached.
	l.reconcile()
	if l.get().Status.Phase != v1.PhaseReady {
		t.Errorf("phase %s after the rotation", l.get().Status.Phase)
	}
	// Nothing secret in the status, the conditions or the event.
	kc := l.get()
	all := kc.Status.Phase
	for _, c := range kc.Status.Conditions {
		all += c.Message
	}
	var ev string
	select {
	case ev = <-rec.Events:
	default:
	}
	if strings.Contains(all+ev, sec["password"]) || strings.Contains(all+ev, "operator-password-1") {
		t.Errorf("a password is in the status or an event")
	}
	if !strings.Contains(ev, "OperatorPasswordRotated") {
		t.Errorf("event %q", ev)
	}
	// The same counter again does nothing.
	n := l.f.Calls["setPassword"]
	for i := 0; i < 3; i++ {
		l.reconcile()
	}
	if l.f.Calls["setPassword"] != n {
		t.Errorf("the rotation was done again")
	}
	// A higher counter rotates again.
	old := l.opSecret()["password"]
	l.rotate(2)
	l.reconcile()
	if l.opSecret()["password"] == old || l.get().Status.OperatorPasswordRotation != 2 {
		t.Errorf("second rotation: %v", l.opSecret())
	}
}

// A kill between the change of the password in the cluster and the change of the Secret:
// the next pass finishes the rotation and does not change the password a second time.
func TestRotationKilledBetweenTheTwoStepsIsFinished(t *testing.T) {
	l := rotating(t)
	updates := 0
	fail := true
	l.wrap(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
		if s, ok := obj.(*corev1.Secret); ok && s.Name == "kdb-operator" {
			updates++
			// The first update writes the key next; the second would make it the password.
			if updates == 2 && fail {
				fail = false
				return errors.New("the process was killed")
			}
		}
		return c.Update(ctx, obj, opts...)
	}})
	l.rotate(1)
	if _, err := l.r.Reconcile(context.Background(), reqOf(l)); err == nil {
		t.Fatalf("the kill was not seen")
	}
	sec := l.opSecret()
	if sec["next"] == "" || sec["password"] != "operator-password-1" {
		t.Fatalf("the state after the kill: %v", sec)
	}
	if l.f.OperatorPassword != sec["next"] {
		t.Fatalf("the cluster has %q, the Secret holds next %q", l.f.OperatorPassword, sec["next"])
	}
	n := l.f.Calls["setPassword"]
	// The current password no longer signs in; the operator uses next to observe and finishes.
	l.reconcile()
	l.reconcile()
	sec = l.opSecret()
	if sec["password"] != l.f.OperatorPassword || sec["next"] != "" {
		t.Errorf("not finished: %v", sec)
	}
	if l.f.Calls["setPassword"] != n {
		t.Errorf("the password was changed again after the kill")
	}
	if l.get().Status.OperatorPasswordRotation != 1 {
		t.Errorf("rotation %d", l.get().Status.OperatorPasswordRotation)
	}
	if l.get().Status.Phase != v1.PhaseReady {
		t.Errorf("phase %s", l.get().Status.Phase)
	}
}

func TestRotationThatTheClusterRefusesIsRetriedAndLeavesThePasswordAlone(t *testing.T) {
	l := rotating(t)
	l.f.PasswordErr = errors.New("422 weak password")
	l.rotate(1)
	l.reconcile()
	if c := cond(l.get(), v1.ConditionProgressing); c == nil || c.Reason != "RotationFailed" {
		t.Fatalf("%+v", c)
	}
	if l.opSecret()["password"] != "operator-password-1" || l.get().Status.OperatorPasswordRotation != 0 {
		t.Errorf("the password changed although the cluster refused")
	}
	// The cause goes: the next pass rotates, with the same next key (not a new one each time).
	next := l.opSecret()["next"]
	l.f.PasswordErr = nil
	l.reconcile()
	if l.opSecret()["password"] != next || l.get().Status.OperatorPasswordRotation != 1 {
		t.Errorf("%v", l.opSecret())
	}
}

func TestRotationIsHeldWhileBusy(t *testing.T) {
	l := rotating(t)
	l.f.RebalanceState = "running"
	l.rotate(1)
	l.reconcile()
	if l.f.Calls["setPassword"] != 0 || l.opSecret()["password"] != "operator-password-1" {
		t.Errorf("rotated during a rebalance")
	}
	if c := cond(l.get(), v1.ConditionProgressing); c == nil {
		t.Errorf("no word on it")
	}
	l.f.RebalanceState = "idle"
	l.reconcile()
	if l.get().Status.OperatorPasswordRotation != 1 {
		t.Errorf("not rotated after the rebalance")
	}
}

var _ = formation.OperatorUser

// An error of a later step of the pass that did the rotation does not make the next pass rotate again.
func TestRotationCounterIsWrittenAtOnce(t *testing.T) {
	l := rotating(t)
	l.rotate(1)
	// The pass fails after the rotation (the budget cannot be written).
	l.wrap(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
		if _, ok := obj.(*policyv1.PodDisruptionBudget); ok {
			return errors.New("api unavailable")
		}
		return c.Update(ctx, obj, opts...)
	}})
	l.f.Calls["setPassword"] = 0
	_, _ = l.r.Reconcile(context.Background(), reqOf(l))
	if l.get().Status.OperatorPasswordRotation != 1 {
		t.Fatalf("counter %d", l.get().Status.OperatorPasswordRotation)
	}
	n := l.f.Calls["setPassword"]
	for i := 0; i < 3; i++ {
		_, _ = l.r.Reconcile(context.Background(), reqOf(l))
	}
	if l.f.Calls["setPassword"] != n {
		t.Errorf("the rotation was done again after an error of a later step")
	}
}

// Once the rotation is confirmed on every live server the previous password is removed from the Secret; a
// server that is not live holds it back (review 3, L6).
func TestPreviousPasswordIsRemovedWhenEveryServerAcceptsTheNewOne(t *testing.T) {
	l := rotating(t)
	l.rotate(1)
	l.f.Catalog[id(2)] = "suspect"
	l.reconcile()
	l.reconcile()
	if l.opSecret()["previous"] == "" {
		t.Fatalf("previous was removed while a server is not live: %v", l.opSecret())
	}
	l.f.Catalog[id(2)] = "live"
	l.reconcile()
	l.reconcile()
	sec := l.opSecret()
	if _, has := sec["previous"]; has || sec["password"] == "" || sec["password"] != l.f.OperatorPassword {
		t.Errorf("secret %v, cluster %q", sec, l.f.OperatorPassword)
	}
	if l.get().Status.OperatorPasswordRotation != 1 {
		t.Errorf("rotation %d", l.get().Status.OperatorPasswordRotation)
	}
}
