// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/importdb"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transfer"
)

// ApplyIncomingDoor proves on a server that the private database of an incoming transfer is shut on every instance of it, and, unless only the rules are to be
// proved, ends the sessions of other roles there and checks its objects.
const ApplyIncomingDoor = "import.door"

type doorOp struct {
	Name, Role string
	ProveOnly  bool
}

// IncomingDoor runs the proof of the closed private database on this server and on every other one. A server that cannot be asked is a failure: the step is tried again.
func (o *Ops) IncomingDoor(ctx context.Context, priv, role string, proveOnly bool) error {
	op := doorOp{Name: priv, Role: role, ProveOnly: proveOnly}
	if err := o.incomingDoorLocal(ctx, op); err != nil {
		return err
	}
	if o.Fanout == nil {
		return nil
	}
	others, err := o.Fanout.Others(ctx)
	if err != nil {
		return transfer.Errorf(transfer.CodeSessionLost, true, "the other servers cannot be read; the step is tried again")
	}
	for _, s := range others {
		if err := o.Fanout.Apply(ctx, s.ID, ApplyIncomingDoor, op); err != nil {
			return transfer.Errorf(transfer.CodeSessionLost, true, "the private database of the transfer is not proved shut on server %s; the step is tried again: %s", s.ID, firstSentence(err))
		}
	}
	return nil
}

func (o *Ops) incomingDoorLocal(ctx context.Context, op doorOp) error {
	if !importdb.HasPrefix(op.Name) || op.Role == "" {
		return errors.New("this database cannot be changed")
	}
	if o.Local == nil {
		return errors.New("this server has no instance")
	}
	ids, err := o.Local.RunningInstances(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := o.instanceShut(ctx, id, op); err != nil {
			return err
		}
	}
	return nil
}

func (o *Ops) instanceShut(ctx context.Context, id int, op doorOp) error {
	for attempt := 0; ; attempt++ {
		refused, err := o.Local.LoginRefused(ctx, id, op.Name, op.Role)
		if err != nil {
			return err
		}
		if refused {
			break
		}
		if attempt >= 25 {
			return transfer.Errorf(transfer.CodeSessionLost, true, "instance %d of this server does not refuse logins to the private database yet; the step is tried again", id)
		}
		if err := o.Local.ReloadInstance(ctx, id); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	if op.ProveOnly {
		return nil
	}
	c, err := o.Local.InstanceConn(ctx, id, op.Name)
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "3D000" {
		return nil // the instance does not hold the database (yet): no session of it, no object in it
	}
	if err != nil {
		return fmt.Errorf("instance %d: %w", id, err)
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if _, err := c.Exec(ctx, "SET search_path = pg_catalog"); err != nil {
		return err
	}
	return checkDoor(ctx, c, op.Name)
}

// LoginWaitReporter is the part of the fanout that asks another server for the longest authentication_timeout of the instances it runs (membership.Manager
// implements it, the internal call POST /door/logins).
type LoginWaitReporter interface {
	LoginWait(ctx context.Context, server string) (int, error)
}

// LoginWaitResult is the answer of the internal call POST /door/logins.
type LoginWaitResult struct {
	Seconds int `json:"seconds"`
}

// LoginWaitLocal is the longest authentication_timeout, in seconds, of the instances that this server runs. It is a setting of each instance, so every one is read; an
// instance that cannot be read is an error.
func (o *Ops) LoginWaitLocal(ctx context.Context) (int, error) {
	if o.Local == nil {
		return 0, errors.New("this server has no instance")
	}
	ids, err := o.Local.RunningInstances(ctx)
	if err != nil {
		return 0, err
	}
	longest := 0
	for _, id := range ids {
		n, err := o.instanceLoginWait(ctx, id)
		if err != nil {
			return 0, fmt.Errorf("instance %d: %w", id, err)
		}
		longest = max(longest, n)
	}
	return longest, nil
}

func (o *Ops) instanceLoginWait(ctx context.Context, id int) (int, error) {
	c, err := o.Local.InstanceConn(ctx, id, "postgres")
	if err != nil {
		return 0, err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	var s string
	if err := c.QueryRow(ctx, `SELECT setting FROM pg_catalog.pg_settings WHERE name OPERATOR(pg_catalog.=) 'authentication_timeout'`, pgx.QueryExecModeExec).Scan(&s); err != nil {
		return 0, err
	}
	return strconv.Atoi(s)
}

// LoginsUnderWay is how long after the rules are proved a session can still come in that a server began under the old ones: the longest authentication_timeout of
// any instance of any server. A server that cannot be asked is a failure: the step is tried again.
func (o *Ops) LoginsUnderWay(ctx context.Context) (time.Duration, error) {
	longest, err := o.LoginWaitLocal(ctx)
	if err != nil {
		return 0, transfer.Errorf(transfer.CodeSessionLost, true, "the authentication_timeout of this server cannot be read; the step is tried again: %s", firstSentence(err))
	}
	if o.Fanout != nil {
		others, err := o.Fanout.Others(ctx)
		if err != nil {
			return 0, transfer.Errorf(transfer.CodeSessionLost, true, "the other servers cannot be read; the step is tried again")
		}
		rep, ok := o.Fanout.(LoginWaitReporter)
		if !ok && len(others) > 0 {
			return 0, errors.New("the other servers cannot be asked for authentication_timeout")
		}
		for _, s := range others {
			n, err := rep.LoginWait(ctx, s.ID)
			if err != nil {
				return 0, transfer.Errorf(transfer.CodeSessionLost, true, "the authentication_timeout of server %s cannot be read; the step is tried again: %s", s.ID, firstSentence(err))
			}
			longest = max(longest, n)
		}
	}
	return time.Duration(longest+2) * time.Second, nil
}
