// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

// PassTimeout bounds one pass over one resource.
const PassTimeout = 2 * time.Minute

// ClusterAnnotation on the headless Service names the cluster that made it: the
// name of that Service is fixed, so a second cluster in the namespace must never
// adopt or delete it.
const ClusterAnnotation = "db.kingresdb.com/cluster"

// VersionAnnotation on the StatefulSet holds the KingresDB version that the
// operator last wrote into the pod template. While an update is staged the
// template keeps this version, and not whatever version kingresd reports (a
// string that need not be an image tag).
const VersionAnnotation = "db.kingresdb.com/template-version"

type passKey struct{}

// pass is the state of one pass: whether a condition Progressing was set in it.
type pass struct{ progress, waiting bool }

func withPass(ctx context.Context) context.Context { return context.WithValue(ctx, passKey{}, &pass{}) }

func passOf(ctx context.Context) *pass {
	p, _ := ctx.Value(passKey{}).(*pass)
	return p
}

// progress sets Progressing=True with a reason that the pass owns: a pass that
// does not set it again removes it when the status is written (settleProgress),
// so a reason such as ScaleHeld never outlives the state it described.
func (r *Reconciler) progress(ctx context.Context, kc *v1.KingresCluster, reason, msg string) {
	if p := passOf(ctx); p != nil {
		p.progress = true
	}
	r.setCondition(kc, v1.ConditionProgressing, metav1.ConditionTrue, reason, msg)
}

func settleProgress(ctx context.Context, kc *v1.KingresCluster) {
	if p := passOf(ctx); p != nil && !p.progress {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionProgressing)
	}
	if p := passOf(ctx); p != nil && !p.waiting {
		meta.RemoveStatusCondition(&kc.Status.Conditions, v1.ConditionDrainWaiting)
	}
}

func (r *Reconciler) reader() client.Reader {
	if r.Reader != nil {
		return r.Reader
	}
	return r.Client
}

// namespaceOwner returns the name of the cluster that owns the namespace: the one
// with the oldest creation time (the lower name when equal). It is empty when
// the resource is alone.
func (r *Reconciler) namespaceOwner(ctx context.Context, kc *v1.KingresCluster) (string, error) {
	var l v1.KingresClusterList
	if err := r.reader().List(ctx, &l, client.InNamespace(kc.Namespace)); err != nil {
		return "", err
	}
	items := l.Items
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i].CreationTimestamp, items[j].CreationTimestamp
		if !a.Equal(&b) {
			return a.Before(&b)
		}
		return items[i].Name < items[j].Name
	})
	for _, c := range items {
		if c.DeletionTimestamp.IsZero() {
			return c.Name, nil
		}
	}
	return "", nil
}

// ---- the bearer tokens of the operator's account, kept until a server says 401 ----

func tokenKey(kc *v1.KingresCluster, server string) string {
	return kc.Namespace + "/" + kc.Name + "/" + server
}

func (r *Reconciler) token(kc *v1.KingresCluster, server string) string {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	k := tokenKey(kc, server)
	t, ok := r.tokens[k]
	if !ok {
		return ""
	}
	// A token is not used in the last minute of its life: the call that carries it would meet the expiry.
	if !t.expires.IsZero() && !r.now().Time.Add(tokenMargin).Before(t.expires) {
		delete(r.tokens, k)
		return ""
	}
	return t.value
}

// tokenMargin is how long before its expiry a kept token is replaced.
const tokenMargin = time.Minute

func (r *Reconciler) setToken(kc *v1.KingresCluster, server, tok string) {
	r.setTokenUntil(kc, server, tok, time.Time{})
}

func (r *Reconciler) setTokenUntil(kc *v1.KingresCluster, server, tok string, expires time.Time) {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	if r.tokens == nil {
		r.tokens = map[string]keptToken{}
	}
	if tok == "" {
		delete(r.tokens, tokenKey(kc, server))
		return
	}
	r.tokens[tokenKey(kc, server)] = keptToken{value: tok, expires: expires}
	delete(r.loginNotBefore, tokenKey(kc, server))
}

// forgetTokens drops every kept session of a cluster (a call answered 401 with one of them).
func (r *Reconciler) forgetTokens(kc *v1.KingresCluster) {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	prefix := kc.Namespace + "/" + kc.Name + "/"
	for k := range r.tokens {
		if strings.HasPrefix(k, prefix) {
			delete(r.tokens, k)
		}
	}
}

type keptToken struct {
	value   string
	expires time.Time
}

// Bounds of the wait after a 429.
const (
	defaultLoginWait = 10 * time.Second
	maxLoginWait     = 5 * time.Minute
)

// backoffError is the answer of a sign-in that was not tried because the server asked to wait.
type backoffError struct {
	id   string
	wait time.Duration
}

func (e *backoffError) Error() string {
	return fmt.Sprintf("the sign-in on %s is held for %s: the server limited the logins (429)", e.id, e.wait.Round(time.Second))
}
func (e *backoffError) RetryAfter() time.Duration { return e.wait }

// loginWait is how long a sign-in on the server is still held back; zero when it may be tried.
func (r *Reconciler) loginWait(kc *v1.KingresCluster, server string) time.Duration {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	until, ok := r.loginNotBefore[tokenKey(kc, server)]
	if !ok {
		return 0
	}
	if d := until.Sub(r.now().Time); d > 0 {
		return d
	}
	delete(r.loginNotBefore, tokenKey(kc, server))
	return 0
}

// noteLoginError starts the hold after a 429 and honours the wait that the server named.
func (r *Reconciler) noteLoginError(kc *v1.KingresCluster, server string, err error) {
	var lim formation.Limited
	var ra formation.RetryAfterer
	wait := time.Duration(0)
	if errors.As(err, &ra) {
		wait = ra.RetryAfter()
	}
	if !errors.As(err, &lim) || !lim.RateLimited() {
		return
	}
	if wait <= 0 {
		wait = defaultLoginWait
	}
	if wait > maxLoginWait {
		wait = maxLoginWait
	}
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	if r.loginNotBefore == nil {
		r.loginNotBefore = map[string]time.Time{}
	}
	r.loginNotBefore[tokenKey(kc, server)] = r.now().Time.Add(wait)
}

// event records an event on the resource when a recorder is set.
func (r *Reconciler) event(kc *v1.KingresCluster, typ, reason, msg string) {
	if r.Recorder != nil {
		r.Recorder.Event(kc, typ, reason, msg)
	}
}

var _ = corev1.EventTypeNormal

// soft turns the refusal to take over an object that is not the operator's into a condition
// of its own, with a Warning event when it appears, and lets the pass go on. Any other error
// is returned. A nil error clears the condition.
func (r *Reconciler) soft(kc *v1.KingresCluster, cond string, err error) error {
	var nm *ErrNotManaged
	var oc *ErrOtherCluster
	if errors.As(err, &nm) || errors.As(err, &oc) {
		if !meta.IsStatusConditionTrue(kc.Status.Conditions, cond) {
			r.event(kc, corev1.EventTypeWarning, cond, err.Error())
		}
		r.setCondition(kc, cond, metav1.ConditionTrue, "ObjectNotManaged", err.Error())
		return nil
	}
	if err == nil {
		meta.RemoveStatusCondition(&kc.Status.Conditions, cond)
	}
	return err
}
