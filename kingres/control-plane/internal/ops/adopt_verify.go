// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/task"
)

// adoptServerWait is how long a step of an adoption waits for one server that cannot be reached, or that keeps refusing, before the step fails. An adoption
// holds the exclusion of a failover while it runs (migration 0051), so it never waits for a server without a limit: a server that is gone for good fails the
// task, which frees the exclusion, and the administrator starts the adoption again.
var adoptServerWait = 3 * time.Minute

// adoptChangedError says that the instance that a server answers with is not the one that the request saw: a failover, or another move of a primary of a group that
// holds the database, happened while the task ran. The task fails at once (it is not retried) and is started again.
type adoptChangedError struct {
	server string
	// msg replaces the text when the cause is not a move (a fingerprint that was never recorded)
	msg string
}

func (e *adoptChangedError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return "the primary of the database changed on server " + e.server + " since the request (a failover or a move of a primary): start the adoption again"
}

// adoptGuard compares the fingerprint that the request recorded for a server ("" is this server) with the one it answers with now. A server that cannot be read gives
// the error of the read, not adoptChangedError.
func (o *Ops) adoptGuard(ctx context.Context, p adoptParams, server string) error {
	key := server
	if key == "" {
		key = o.ServerHost
	}
	want := p.Fingerprints[key]
	if want == "" {
		// a server that has the database must have a recorded fingerprint: without it nothing could tell that a primary moved (fail closed)
		return &adoptChangedError{server: key, msg: "no fingerprint of the instance of server " + key + " was recorded with the request; start the adoption again"}
	}
	var got string
	if server == "" {
		in, err := o.InspectDatabaseLocalShallow(ctx, p.Name)
		if err != nil {
			return err
		}
		got = in.Fingerprint
	} else {
		ins, ok := o.Fanout.(DatabaseInspector)
		if !ok {
			return errors.New("this server cannot read the other servers")
		}
		in, err := ins.InspectDatabase(ctx, server, DatabaseInspectRequest{Database: p.Name, Shallow: true})
		if err != nil {
			return err
		}
		got = in.Fingerprint
	}
	if got != want {
		return &adoptChangedError{server: key}
	}
	return nil
}

// adoptPerServer builds one step for each of the other servers, with a bounded wait for the server (see adoptServerWait).
func (o *Ops) adoptPerServer(servers []string, name string, f func(ctx context.Context, env *task.Env, server string) error) []task.Step {
	steps := make([]task.Step, 0, len(servers))
	for _, s := range servers {
		steps = append(steps, task.Step{Name: fmt.Sprintf(name, s), Run: func(ctx context.Context, env *task.Env) error {
			p, err := inputOf[adoptParams](env.Task)
			if err != nil {
				return err
			}
			// a change of the primary fails the step at once; a server that cannot be read is waited for like any other call
			var changed error
			err = o.onServerWithin(ctx, env, s, strings.ToLower(fmt.Sprintf(name, s)), adoptServerWait, func() error {
				if gerr := o.adoptGuard(ctx, p, s); gerr != nil {
					var ch *adoptChangedError
					if errors.As(gerr, &ch) {
						changed = gerr
						return nil
					}
					return gerr
				}
				return f(ctx, env, s)
			})
			if err != nil {
				return err
			}
			return changed
		}})
	}
	return steps
}

// InspectDatabaseLocalShallow reads the row of pg_database of a database on this server and opens no connection to it.
func (o *Ops) InspectDatabaseLocalShallow(ctx context.Context, name string) (DatabaseInspection, error) {
	return o.InspectDatabaseLocal(ctx, DatabaseInspectRequest{Database: name, Shallow: true})
}

// adoptQuerier is what adoptTrustAgain needs of a connection or a transaction.
type adoptQuerier interface {
	extguard.Querier
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// adoptTrustAgain is the part of the preflight that must hold at the moment the ledger is installed (the install is a superuser's statement in a database that
// somebody else owns, and the preflight is a statement about an earlier moment): no sharding catalog, no schema kingres that no extension owns, every extension of
// KingresDB that is installed passes the trust check, and no event trigger runs a function that a role that is not a superuser owns.
func adoptTrustAgain(ctx context.Context, c adoptQuerier) error {
	rows, err := c.Query(ctx, `SELECT extname::pg_catalog.text FROM pg_catalog.pg_extension`)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return err
		}
		have[n] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if have[extguard.Shard] {
		return errors.New("the database changed since the request: kingres_shard is installed in it now")
	}
	kingres := false
	for _, n := range extguard.All {
		kingres = kingres || have[n]
	}
	var schema bool
	if err := c.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname = 'kingres')`).Scan(&schema); err != nil {
		return err
	}
	if schema && !kingres {
		return errors.New("the database changed since the request: a schema kingres that no extension owns is there now")
	}
	if kingres {
		rs, err := extguard.VerifyAll(ctx, c, extguard.All...)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.Err != nil {
				return fmt.Errorf("the database changed since the request: %w", r.Err)
			}
		}
	}
	list, more, err := readEventTriggers(ctx, c)
	if err != nil {
		return err
	}
	if more {
		return errors.New("the database changed since the request: it has more than 20 event triggers that no extension owns")
	}
	for _, e := range list {
		if !e.Safe {
			return fmt.Errorf("the database changed since the request: the event trigger %s is not one that can stay (its function is not a superuser's in a closed schema of an extension)", e.Name)
		}
	}
	return nil
}

// verifyAdopted reads the database again on every server that has it, right before the commit of the adoption, and fails when it is not as the request asked: the
// owner, the durability, and (for the ledger) an extension that is installed, trusted, current, consistent and has a chain. It returns the identity of the chain on
// this server, for the record. A server that does not answer within adoptServerWait fails the task.
func (o *Ops) verifyAdopted(ctx context.Context, env *task.Env, p adoptParams) (string, error) {
	owner := adoptFirst(p.Owner, p.OwnerBefore)
	check := func(server string, in DatabaseInspection) error {
		switch {
		case !in.Exists:
			return fmt.Errorf("the database is not on server %s", server)
		case p.Fingerprints[server] == "" || in.Fingerprint == "":
			return &adoptChangedError{server: server, msg: "no fingerprint of the instance of server " + server + ": start the adoption again"}
		case in.Fingerprint != p.Fingerprints[server]:
			return &adoptChangedError{server: server}
		case in.Private || !in.AllowConn || in.Template || !in.Connected:
			return fmt.Errorf("the database cannot be read on server %s", server)
		case in.Owner != owner:
			return fmt.Errorf("the owner of the database on server %s is %s, not %s", server, in.Owner, owner)
		case p.Durability != "" && in.SyncCommit != durabilityGUC[p.Durability]:
			return fmt.Errorf("the durability of the database on server %s was not applied", server)
		case in.ShardPresent || in.SchemaForeign:
			return fmt.Errorf("the database on server %s changed since the request (a sharding catalog or an untrusted schema)", server)
		}
		if p.LedgerMode == "optIn" {
			switch {
			case !in.LedgerPresent:
				return fmt.Errorf("the ledger is not installed on server %s", server)
			case in.LedgerLibrary != "" && in.LedgerVersion != in.LedgerLibrary:
				return fmt.Errorf("the ledger on server %s is not the current version", server)
			case in.LedgerChainID == "":
				return fmt.Errorf("the ledger on server %s has no chain identity", server)
			case in.LedgerVerifyProblems != 0:
				return fmt.Errorf("the ledger on server %s does not verify (%d)", server, in.LedgerVerifyProblems)
			}
		}
		return nil
	}
	self, err := o.InspectDatabaseLocal(ctx, DatabaseInspectRequest{Database: p.Name})
	if err != nil {
		return "", err
	}
	if err := check(o.ServerHost, self); err != nil {
		return "", err
	}
	for _, s := range p.Servers {
		ins, ok := o.Fanout.(DatabaseInspector)
		if !ok {
			return "", errors.New("this server cannot read the other servers to verify the adoption")
		}
		var in DatabaseInspection
		err := o.onServerWithin(ctx, env, s, "verify the database on server "+s, adoptServerWait, func() error {
			var e error
			in, e = ins.InspectDatabase(ctx, s, DatabaseInspectRequest{Database: p.Name})
			return e
		})
		if err != nil {
			return "", err
		}
		if err := check(s, in); err != nil {
			return "", err
		}
	}
	if p.LedgerMode == "optIn" {
		return self.LedgerChainID, nil
	}
	return "", nil
}
