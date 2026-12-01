// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package controller

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/KingresDB/Kingres/kingres/operator/api/v1alpha1"
	"github.com/KingresDB/Kingres/kingres/operator/internal/builder"
	"github.com/KingresDB/Kingres/kingres/operator/internal/formation"
)

// rotatePassword carries out the rotation of the password of the operator's own
// account when spec.auth.rotateOperatorPassword is higher than the value last
// carried out (design 16.5). The order is the one that cannot lock the operator
// out:
//
//  1. the new password is written to a second key (next) of the Secret;
//  2. updateRole is called with the current session;
//  3. the new password becomes the current one (password), the old one is kept as
//     previous, and next is removed.
//
// A kill between the steps is resolved by the next pass: if next exists, the
// operator tries the current password; when that no longer signs in and next does,
// step 2 was done and only step 3 is left. The new password is never in the status,
// an event or a log.
func (r *Reconciler) rotatePassword(ctx context.Context, kc *v1.KingresCluster, cl Cluster, o *observation) error {
	want := kc.Spec.Auth.RotateOperatorPassword
	if want <= kc.Status.OperatorPasswordRotation {
		return nil
	}
	if o.busy || kc.Status.Scale.Phase != "" || updateRunning(kc) {
		r.progress(ctx, kc, "RotationHeld", "the rotation of the operator's password is held while "+busyMessage(kc, o))
		return nil
	}
	name := builder.SecretPrefix(kc) + "-operator"
	var sec corev1.Secret
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &sec); err != nil {
		return err
	}
	cur := strings.TrimRight(string(sec.Data["password"]), "\n")
	next := strings.TrimRight(string(sec.Data["next"]), "\n")

	if next == "" {
		n, err := randomText(32)
		if err != nil {
			return err
		}
		next = n
		sec.Data["next"] = []byte(next)
		if err := r.Update(ctx, &sec); err != nil {
			return fmt.Errorf("writing the new password to a second key of %s: %w", name, err)
		}
	}
	// Has the cluster the new password already (step 2 was done by an earlier pass)?
	done := false
	if _, err := cl.Login(ctx, o.leader, formation.OperatorUser, cur); err != nil {
		if _, err2 := cl.Login(ctx, o.leader, formation.OperatorUser, next); err2 == nil {
			done = true
		}
	}
	if !done {
		if err := cl.SetPassword(ctx, o.leader, o.bearer, formation.OperatorUser, next); err != nil {
			r.progress(ctx, kc, "RotationFailed", "the password of the operator's account was not changed: "+err.Error())
			return nil
		}
	}
	// Step 3.
	sec.Data["previous"] = []byte(cur)
	sec.Data["password"] = []byte(next)
	delete(sec.Data, "next")
	if err := r.Update(ctx, &sec); err != nil {
		return fmt.Errorf("making the new password the current one in %s: %w", name, err)
	}
	for _, s := range o.servers {
		r.setToken(kc, s.ID, "") // sessions of the old password are not reused
	}
	kc.Status.OperatorPasswordRotation = want
	// The counter is written at once: an error of a later step of this pass must not make the
	// next pass rotate again with a new password.
	if err := r.Status().Update(ctx, kc); err != nil {
		return fmt.Errorf("writing the rotation counter: %w", err)
	}
	r.event(kc, corev1.EventTypeNormal, "OperatorPasswordRotated", "the password of the operator's account was rotated")
	return nil
}

// dropPreviousPassword removes the key previous of the Secret of the operator's account once the rotation
// is done and every live server has accepted a fresh sign-in with the current password: the old password
// is then of no use to anybody (review 3, L6). Until then it stays, so that a person can recover from an
// interrupted rotation. A server that is not live holds it back; the next pass looks again.
func (r *Reconciler) dropPreviousPassword(ctx context.Context, kc *v1.KingresCluster, cl Cluster, o *observation) error {
	if kc.Status.OperatorPasswordRotation == 0 || kc.Spec.Auth.RotateOperatorPassword > kc.Status.OperatorPasswordRotation {
		return nil
	}
	name := builder.SecretPrefix(kc) + "-operator"
	var sec corev1.Secret
	if err := r.reader().Get(ctx, client.ObjectKey{Namespace: kc.Namespace, Name: name}, &sec); err != nil {
		return err
	}
	if len(sec.Data["previous"]) == 0 || len(sec.Data["next"]) != 0 {
		return nil
	}
	cur := strings.TrimRight(string(sec.Data["password"]), "\n")
	if len(o.servers) == 0 {
		return nil
	}
	for _, s := range o.servers {
		if s.Status != "live" {
			return nil
		}
		if _, err := cl.Login(ctx, s.ID, formation.OperatorUser, cur); err != nil {
			return nil
		}
	}
	delete(sec.Data, "previous")
	if err := r.Update(ctx, &sec); err != nil {
		return fmt.Errorf("removing the previous password from %s: %w", name, err)
	}
	return nil
}
