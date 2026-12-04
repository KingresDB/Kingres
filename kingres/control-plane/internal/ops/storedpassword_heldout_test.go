// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

func wantHeldOut(t *testing.T, err error) {
	t.Helper()
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.UnsupportedOp || !strings.Contains(p.Detail, secretstore.HeldOutMessage) {
		t.Fatalf("want unsupported_operation with the sentence of the release, got %v", err)
	}
}

// The owner decision of 2026-12-04: the stored LDAP bind password is held out of 0.3.0. Every operation refuses with the existing code unsupported_operation,
// and a rule that names a reference is refused in validation with the same sentence.
func TestStoredBindPasswordIsHeldOut(t *testing.T) {
	w := ruleWorld(t) // stored with the gate open, as 0.3.1 will have it
	restore := secretstore.SetStoredPasswordAvailable(false)
	defer restore()
	ctx := context.Background()
	o := w.leaderOps()
	_, err := o.StageLdapBindSecret(ctx, "alice", "dir2", secReq("pw-pw-pw-pw"))
	wantHeldOut(t, err)
	_, err = o.ActivateLdapBindSecret(ctx, "alice", "dir", 1)
	wantHeldOut(t, err)
	_, err = o.DeleteLdapBindSecret(ctx, "alice", "dir")
	wantHeldOut(t, err)
	_, err = o.ConfirmLdapBindPasswordChanged(ctx, "dir", "")
	wantHeldOut(t, err)
	err = o.checkLdapRules(ctx, []api.NetworkAccessRule{searchRule("dir", nil)}, nil)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Status != 422 || !strings.Contains(secJSON(p), secretstore.HeldOutMessage) || !strings.Contains(secJSON(p), "bindPasswordRef") {
		t.Fatalf("a rule with a reference: %v", err)
	}
	// a rule without a reference (anonymous search and bind) is unaffected
	anon := searchRule("", func(x *api.NetworkRuleOptions) { x.BindDN, x.AcknowledgeClearPassword = "", false })
	if err := o.checkLdapRules(ctx, []api.NetworkAccessRule{anon}, nil); err != nil {
		t.Fatalf("an anonymous search was refused: %v", err)
	}
}

// While the feature is held out the reconcile and the alert check do nothing (no record exists, and the loops must not touch the store).
func TestSecretLoopsDoNothingWhileHeldOut(t *testing.T) {
	w := ruleWorld(t)
	restore := secretstore.SetStoredPasswordAvailable(false)
	defer restore()
	o := w.leaderOps()
	if changed, err := o.ReconcileSecrets(context.Background()); changed || err != nil {
		t.Fatalf("%v %v", changed, err)
	}
	if err := o.CheckSecretAlerts(context.Background(), nil); err != nil {
		t.Fatalf("%v", err)
	}
}
