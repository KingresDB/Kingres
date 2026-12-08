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

// ErrRotationStale is the error of a run that was opened before another run rotated the transfer: it must not make a second role of the same generation.
var ErrRotationStale = errors.New("livetransfer: the transfer was rotated by another run")

// ErrSequencesNotNow is the error of a setting of the sequences of a transfer that is not copying or streaming.
var ErrSequencesNotNow = errors.New("livetransfer: the transfer is not in a state in which its sequences are set")

// ErrNotRotatable is the error of a rotation of a transfer that is not copying or streaming any more (an abandon, a pause or a break began).
var ErrNotRotatable = errors.New("livetransfer: the transfer is not in a state that can be rotated")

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
		if err := r.dropRoles(ctx, stale); err != nil {
			return err
		}
		return ErrOldRoleRemoved
	}
	if err := r.mayRotate(ctx); err != nil {
		return err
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
		if err := r.ensureOnSource(ctx, have, Object{Side: SideSource, Kind: KindRole, Name: role, Group: g.Group}, g.Group, stmts); err != nil {
			return err
		}
	}
	if err := r.mayRotate(ctx); err != nil {
		return err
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
	if err := r.mayRotate(ctx); err != nil {
		return err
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
	var failed, loginOpen int
	for _, o := range objs {
		dis, err := DisableRoleNamed(r.Identity.ID, o.Name)
		if err != nil {
			return err
		}
		// The login of the old role is shut first (NOLOGIN, no password, its sessions ended). A statement that fails is not ignored: the drop is still tried, and when it
		// cannot be made either the role may still have a usable login, which the error says so that the next pass shuts it again and the keeper logs it.
		var disableErr error
		for _, st := range dis {
			if err := r.Source.Exec(ctx, o.Group, st); err != nil && disableErr == nil {
				disableErr = err
			}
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
			if disableErr != nil {
				loginOpen++
			}
			continue
		}
		if err := r.Journal.Mark(ctx, o, ObjDropped); err != nil {
			return err
		}
	}
	if loginOpen > 0 {
		return fmt.Errorf("%w: %d old role(s), the login of %d of them could not be shut and is shut again at the next pass", ErrOldRoleStays, failed, loginOpen)
	}
	if failed > 0 {
		return fmt.Errorf("%w: %d old role(s)", ErrOldRoleStays, failed)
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

// CopyFinished says whether the initial copy is over: the target lists the tables and every table that every group is expected to publish is ready. An empty
// reading is not ready (the position of a slot, or the absence of a row, is never the proof, rule R6).
func (r *OutRun) CopyFinished(ctx context.Context) (bool, error) {
	states, err := r.Target.TableStates(ctx, r.Identity)
	if err != nil {
		return false, err
	}
	if len(states) == 0 {
		return false, nil
	}
	exp, err := r.expected()
	if err != nil {
		return false, err
	}
	return len(LevelAtCut(map[int]LSN{}, nil, exp, states).Reasons) == 0, nil
}

// RotateFinishedCopies is the automatic rotation of design section 27.6: for every transfer that is copying or streaming and has not been rotated, it looks at the
// target and, when the copy is over, rotates once and records it. A transfer whose secrets do not open, or whose target does not answer, is left for the next pass;
// the first error is returned with the ids that were rotated. It changes no state of a transfer.
func RotateFinishedCopies(ctx context.Context, rows []TransferRow, recs RotationRecords, f RunFactory) ([]int64, error) {
	var done []int64
	var first error
	for _, t := range rows {
		if t.State != StateCopying && t.State != StateStreaming {
			continue
		}
		st, err := recs.State(ctx, t.ID)
		if err != nil {
			first = firstErr(first, err)
			continue
		}
		if st.RotatedAfterCopy {
			continue
		}
		// The password was rotated already (by hand, or by a pass whose mark was lost): it is never rotated a second time "after the copy", only marked.
		// An older role that the rotation could not drop (a session had not ended) is dropped here on every pass until it is gone; only then is the transfer marked.
		if st.RoleGen > 1 {
			if err := finishOldRoles(ctx, t.ID, st.RoleGen, recs, f); err != nil {
				first = firstErr(first, err)
			}
			continue
		}
		run, err := f.Open(ctx, t.ID)
		if err != nil {
			first = firstErr(first, err)
			continue
		}
		ok, err := run.CopyFinished(ctx)
		if err == nil && ok {
			// the mark is made only while the record is still at the generation this pass made (see MarkRotatedAfterCopy)
			wantGen := run.currentGen() + 1
			err = run.Rotate(ctx)
			if err == nil {
				for try := 0; try < 3; try++ {
					if err = recs.MarkRotated(ctx, t.ID, wantGen); err == nil {
						break
					}
				}
			}
			if err == nil {
				done = append(done, t.ID)
			}
		}
		if c, ok := run.Target.(interface{ Close(context.Context) }); ok {
			c.Close(ctx)
		}
		first = firstErr(first, err)
	}
	return done, first
}

func firstErr(a, b error) error {
	if a != nil {
		return a
	}
	return b
}

func (r *OutRun) mayRotate(ctx context.Context) error {
	if r.MayRotate == nil {
		return nil
	}
	return r.MayRotate(ctx)
}

// ensureOnSource runs the statements of an object on the primary of a group every time, whether or not the journal calls the object created: the statement that makes a
// role is one that also sets its password, and a role made by another run holds that run's password, not this one's (review M1). The object is planned first when the
// journal has no entry.
func (r *OutRun) ensureOnSource(ctx context.Context, have map[string]Object, o Object, group int, stmts []Stmt) error {
	if _, ok := have[o.key()]; !ok {
		o.State = ObjPlanned
		if err := r.Journal.Plan(ctx, o); err != nil {
			return err
		}
	}
	for _, st := range stmts {
		if err := r.Source.Exec(ctx, group, st); err != nil {
			return err
		}
	}
	return r.Journal.Mark(ctx, o, ObjCreated)
}

// ErrOldRoleRemoved is the answer of a rotation that found the role of an older generation still on a group and only removed it: no new password was made (review
// N9). Asking again rotates.
var ErrOldRoleRemoved = errors.New("livetransfer: an older role was still there and was removed; no new password was made")

// ErrOldRoleStays is the answer of a rotation that is complete in the record (the new role is in use) but could not drop an older role yet, for example because a
// session of it has not ended: the next call or the next pass of the observer drops it. It is not a failure of the rotation.
var ErrOldRoleStays = errors.New("livetransfer: the rotation is done but an older role could not be dropped yet")

// finishOldRoles is the pass over a transfer that is at a higher generation than the first: the roles of older generations that are still on a group are dropped (the
// drop is repeated on every pass, and what is already dropped is not touched), and the transfer is marked as rotated only when none is left. A run that cannot be
// opened or a drop that fails leaves the transfer unmarked, so the next pass tries again.
func finishOldRoles(ctx context.Context, id int64, gen int, recs RotationRecords, f RunFactory) error {
	run, err := f.Open(ctx, id)
	if err != nil {
		return err
	}
	if c, ok := run.Target.(interface{ Close(context.Context) }); ok {
		defer c.Close(ctx)
	}
	objs, err := run.Journal.Objects(ctx)
	if err != nil {
		return err
	}
	if stale := run.staleRoles(objs, gen); len(stale) > 0 {
		if err := run.dropRoles(ctx, stale); err != nil {
			return err
		}
	}
	return recs.MarkRotated(ctx, id, gen)
}
