// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package formation

import (
	"context"
	"errors"
	"testing"
)

// The administrator's Secret is for the formation and nothing else: a formed cluster whose
// operator account cannot be signed in to (a 429, a 401, a timeout) says so and tries again
// later; it never signs in as the administrator, and it creates no account.
func TestAFormedClusterNeverFallsBackToTheAdministratorOnALimit(t *testing.T) {
	f := NewFake(4)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	adminBefore, roles := f.Logins["root_admin"], f.Calls["createRole"]
	f.LimitLogins, f.RetryAfterSeconds = 1, 30
	err := f.NewFormer(4).Run(context.Background())
	if !errors.Is(err, ErrNoSession) || !errors.Is(err, ErrNotReady) {
		t.Fatalf("want ErrNoSession (retried later), got %v", err)
	}
	if f.Logins["root_admin"] != adminBefore || f.Calls["createRole"] != roles {
		t.Errorf("the administrator was used: logins %d -> %d, createRole %d -> %d", adminBefore, f.Logins["root_admin"], roles, f.Calls["createRole"])
	}
	if len(f.Members) != 2 {
		t.Errorf("a server was added without a session: %v", f.Members)
	}
	// The next pass, with the limit gone, joins the new server.
	if err := f.NewFormer(4).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.Members) != 3 {
		t.Errorf("members %v", f.Members)
	}
}

// Even a 401 does not send a formed cluster to the administrator: the account is there, so a
// refusal is a wrong password or a lost account, and a person must look.
func TestAFormedClusterRejectedWith401IsNotRescuedByTheAdministrator(t *testing.T) {
	f := NewFake(4)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.Roles[OperatorUser] = false // the server does not know the account
	adminBefore := f.Logins["root_admin"]
	err := f.NewFormer(4).Run(context.Background())
	if !errors.Is(err, ErrNoSession) {
		t.Fatalf("got %v", err)
	}
	if f.Logins["root_admin"] != adminBefore {
		t.Errorf("signed in as the administrator")
	}
}

// While the cluster is being formed the operator's account does not exist yet: a 401 is the
// normal answer and the administrator's Secret makes the account. A 429 there is a reason to
// wait, not to use the administrator.
func TestTheFormationUsesTheAdministratorOnlyAfter401(t *testing.T) {
	f := NewFake(3)
	if err := f.NewFormer(3).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.Logins["root_admin"] != 1 {
		t.Errorf("the administrator signed in %d times for the one account", f.Logins["root_admin"])
	}

	g := NewFake(3)
	g.LimitLogins, g.RetryAfterSeconds = 1000, 5
	err := g.NewFormer(3).Run(context.Background())
	if !errors.Is(err, ErrNoSession) {
		t.Fatalf("a limit while forming: %v", err)
	}
	if g.Logins["root_admin"] != 0 {
		t.Errorf("the administrator signed in under a limit")
	}
}
