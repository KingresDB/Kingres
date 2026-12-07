// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// The rotation of the replication password of a push (design section 27.12, R1 to R5). Two roles exist side by side for a moment so that two passwords are valid at
// once: the role of the next generation is made on every group with the same rights, every subscription is moved to it, the record is switched, and only then the
// old role is disabled and dropped. A step that fails before the switch leaves every subscription on a role that still works; the old role is never dropped before
// every subscription has been moved.

// ErrTargetUnreachable is the error of a rotation that cannot reach the target: it is refused, nothing was changed (REST 409 target_unreachable).
var ErrTargetUnreachable = errors.New("target_unreachable")

// Rotator is the secret side of a rotation.
type Rotator interface {
	// Begin returns the password of the role of generation gen: made once and returned again by every later call until Commit (a rotation that resumes on another
	// leader puts the same password into the subscriptions).
	Begin(ctx context.Context, gen int) (string, error)
	// Commit makes generation gen the current one in the record and removes the secret of the old one. It is safe to call again after it has been done.
	Commit(ctx context.Context, gen int) error
}

func (r *OutRun) currentGen() int {
	if r.RoleGen < 1 {
		return 1
	}
	return r.RoleGen
}

// Rotate moves the transfer to the next generation of the replication role and password. It is idempotent: called again after any crash it goes on from the record.
func (r *OutRun) Rotate(ctx context.Context) error {
	if r.Rotation == nil || r.MakeVerifier == nil {
		return errors.New("livetransfer: the run has no way to make a new password")
	}
	cur := r.currentGen()
	objs, err := r.Journal.Objects(ctx)
	if err != nil {
		return err
	}
	// An older role that is still there after the switch is what a crash between the switch and the drop leaves: finish that and nothing else.
	if stale := r.staleRoles(objs, cur); len(stale) > 0 {
		return r.dropRoles(ctx, stale)
	}
	if _, err := r.Target.QueryText(ctx, Stmt{SQL: "SELECT 1"}); err != nil {
		return fmt.Errorf("%w", ErrTargetUnreachable)
	}
	next := cur + 1
	role, err := RoleNameGen(r.Identity.ID, next)
	if err != nil {
		return err
	}
	pw, err := r.Rotation.Begin(ctx, next)
	if err != nil {
		return err
	}
	verifier, err := r.MakeVerifier(pw)
	if err != nil {
		return err
	}
	have, err := r.done(ctx)
	if err != nil {
		return err
	}
	placed, limit, err := r.placedFor()
	if err != nil {
		return err
	}
	for _, g := range r.Groups {
		ts := placed[g.Group]
		if len(ts) == 0 {
			continue
		}
		stmts, err := CreateRole(RoleSpec{ID: r.Identity.ID, Role: role, Database: r.Database, SCRAMVerifier: verifier, ConnLimit: limit, ValidUntil: r.ValidUntil, Tables: ts})
		if err != nil {
			return err
		}
		if err := r.makeOnSource(ctx, have, Object{Side: SideSource, Kind: KindRole, Name: role, Group: g.Group}, g.Group, stmts); err != nil {
			return err
		}
	}
	for _, g := range r.Groups {
		if len(placed[g.Group]) == 0 {
			continue
		}
		spec := SubscriptionSpec{Identity: r.Identity, Group: g.Group, Endpoints: g.Endpoints, Database: r.Database, Role: role, Password: pw, RootCert: r.RootCert, Major: r.TargetMajor, Failover: r.Failover}
		alter, err := AlterSubscriptionConnection(spec)
		if err != nil {
			return err
		}
		if err := r.Target.ExecSecret(ctx, SessionHardening(r.TargetSuper), alter); err != nil {
			return err // the first role still works for every subscription that was not moved, and for the ones that were it is still valid until it is dropped
		}
	}
	if err := r.Rotation.Commit(ctx, next); err != nil {
		return err
	}
	r.RoleGen, r.Password, r.Verifier = next, pw, verifier
	objs, err = r.Journal.Objects(ctx)
	if err != nil {
		return err
	}
	return r.dropRoles(ctx, r.staleRoles(objs, next))
}

// staleRoles are the roles of the transfer on the groups of an older generation than gen that are not dropped. A role of a newer generation is the rotation that
// is being made and is never touched here.
func (r *OutRun) staleRoles(objs []Object, gen int) []Object {
	var out []Object
	for _, o := range objs {
		if o.Side == SideSource && o.Kind == KindRole && o.State != ObjDropped && roleGenOf(o.Name) < gen {
			out = append(out, o)
		}
	}
	return out
}

// dropRoles disables, ends the sessions of and drops each role object on its group, and marks it dropped. An object that cannot be dropped stays and the error is
// returned: the rotation is complete in the record, and the next call (or the teardown) finishes the removal.
func (r *OutRun) dropRoles(ctx context.Context, objs []Object) error {
	var failed int
	for _, o := range objs {
		dis, err := DisableRoleNamed(r.Identity.ID, o.Name)
		if err != nil {
			return err
		}
		for _, st := range dis {
			_ = r.Source.Exec(ctx, o.Group, st)
		}
		drop, err := DropRoleSafe(r.Identity.ID, o.Name, r.Database)
		if err != nil {
			return err
		}
		ok := true
		for _, st := range drop {
			if err := r.Source.Exec(ctx, o.Group, st); err != nil {
				ok = false
				break
			}
		}
		if !ok {
			failed++
			continue
		}
		if err := r.Journal.Mark(ctx, o, ObjDropped); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("livetransfer: %d old role(s) could not be dropped yet", failed)
	}
	return nil
}

// roleGenOf reads the generation out of the name of a role of a transfer (1 for the base name); a name that is not one is 1 << 30, so that it is never taken for old.
func roleGenOf(name string) int {
	if !ValidRoleName(name) {
		return 1 << 30
	}
	i := strings.LastIndex(name, "_r")
	if i < 0 || i < len("kingres_xfer_") {
		return 1
	}
	n, err := strconv.Atoi(name[i+2:])
	if err != nil {
		return 1 << 30
	}
	return n
}
