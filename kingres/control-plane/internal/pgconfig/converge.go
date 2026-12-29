// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// convergeEvery is how often the leader looks for a server whose override file is not the one the
// stored values give (a server that joined, changed its server group or came back from a failed
// apply); retryAfter keeps a server that fails again from being tried over and over.
const (
	convergeEvery = 30 * time.Second
	retryAfter    = time.Minute
	// maxRetryAfter is the longest wait between two attempts for a server that keeps failing (ST-08).
	maxRetryAfter = 10 * time.Minute
)

// Run is the leader's loop that brings servers up to date. A task of a change does not wait for a server that
// is down (P13R-03): it records the server as waiting and ends, and this loop brings the server up to date when it
// answers again. It also covers a new server, a server that moved to another server group and a hand-edited file.
func (l *Leader) Run(ctx context.Context) {
	last := map[string]attempt{}
	t := time.NewTicker(convergeEvery)
	defer t.Stop()
	every := l.ClockEvery
	if every == 0 {
		every = 10 * time.Second
	}
	ck := time.NewTicker(every)
	defer ck.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ck.C:
			l.CheckClocks(ctx)
			continue
		case <-t.C:
		}
		if l.IsLeader == nil || !l.IsLeader(ctx) || l.busy(ctx) {
			continue
		}
		var need []string
		names, dbs, err := l.databaseNames(ctx)
		if err != nil {
			continue
		}
		sn, err := l.snapshotFor(ctx, names, dbs)
		if err != nil {
			continue
		}
		for _, s := range sn.servers {
			st := sn.states[s.ID]
			if st == nil {
				continue // an unreachable server is brought up to date by a later round, when it answers
			}
			req, err := l.buildRequest(ctx, s.ID)
			if err != nil {
				continue
			}
			text, err := instance.RenderConfig(0, req.Values)
			if err != nil {
				continue
			}
			// The override file says nothing of the database-level values: they are compared on the primaries, which
			// may have missed a change while their server was away.
			if HashOf(text) == st.ConfigHash && !databaseBehind(st, req) {
				delete(last, s.ID) // up to date: an earlier attempt worked, the next difference is a new matter
				continue
			}
			// The wait between two attempts is for an attempt that did not work: a server that is behind
			// a configuration that was not tried yet (its group changed since) is brought up to date at once.
			h := HashOf(text + fmt.Sprint(req.Databases, req.Removed))
			p, seen := last[s.ID]
			if seen && p.hash == h && time.Since(p.at) < retryWait(p.tries) {
				continue
			}
			tries := 1
			if seen && p.hash == h {
				tries = p.tries + 1
			}
			last[s.ID] = attempt{at: time.Now(), hash: h, tries: tries}
			need = append(need, s.ID)
		}
		if len(need) == 0 {
			continue
		}
		l.Log.Info("bringing servers up to date with the stored configuration", "servers", need)
		if _, err := l.startConfigTask(ctx, KindApply, SubjectType, SubjectApply, applyInput{Actor: "system", Servers: need}, "system"); err != nil {
			l.Log.Warn("starting the task that brings servers up to date failed", "error", err)
		}
	}
}

// databaseNames are the parameters and the databases that have a database-level value stored or removed.
func (l *Leader) databaseNames(ctx context.Context) (names, dbs []string, err error) {
	vals, err := l.st.values(ctx)
	if err != nil {
		return nil, nil, err
	}
	removed, err := l.st.removedDatabaseValues(ctx)
	if err != nil {
		return nil, nil, err
	}
	nameSet, dbSet := map[string]bool{}, map[string]bool{}
	for _, v := range vals {
		if v.Level == LevelDatabase {
			nameSet[strings.ToLower(v.Name)], dbSet[v.Scope] = true, true
		}
	}
	for db, ns := range removed {
		dbSet[db] = true
		for n := range ns {
			nameSet[strings.ToLower(n)] = true
		}
	}
	return sortedKeys(nameSet), sortedKeys(dbSet), nil
}

// databaseBehind reports whether a running primary of the server holds other database-level values than req asks for.
// A database that the instance does not have, and a server that reports no values per instance, count as up to date.
func databaseBehind(st *StateResponse, req ApplyRequest) bool {
	for _, in := range st.Instances {
		if in.Role != "primary" || !in.Running {
			continue
		}
		for db, values := range req.Databases {
			have, ok := in.DatabaseValues[db]
			if !ok {
				continue
			}
			for n, v := range values {
				if got, set := have[strings.ToLower(n)]; !Dropped(n) && (!set || !sameDatabaseValue(got, v)) {
					return true
				}
			}
		}
		for db, names := range req.Removed {
			for _, n := range names {
				if _, stored := req.Databases[db][n]; stored {
					continue
				}
				if got, set := in.DatabaseValues[db][strings.ToLower(n)]; set && leftOver(req, db, n, got) {
					return true
				}
			}
		}
	}
	return false
}

// leftOver says whether the value that an instance holds for a removed parameter is what the removed setting left there:
// one of the values that were stored for it. Another value was set by somebody else and is not reset. A request of a leader
// of an older release does not say what was stored, and its removals are reset as before.
func leftOver(req ApplyRequest, db, name, got string) bool {
	if req.Leftover == nil {
		return true
	}
	return slices.ContainsFunc(req.Leftover[db][name], func(v string) bool { return sameDatabaseValue(got, v) })
}

// sameDatabaseValue compares a value of pg_db_role_setting with a stored one. PostgreSQL keeps the text as it was
// given, except for lists such as search_path, whose elements it quotes.
func sameDatabaseValue(got, want string) bool {
	plain := strings.NewReplacer(`"`, "", " ", "")
	return got == want || plain.Replace(got) == plain.Replace(want)
}

// attempt is the last time a server was brought up to date, and the configuration it was brought up to.
type attempt struct {
	at   time.Time
	hash string
	// tries counts the attempts made for this configuration without the server ever being seen up to date.
	tries int
}

// retryWait is the wait before the next attempt for a server that was tried tries times for the same
// configuration and is still not up to date: one minute, then twice as long each time, at most ten minutes
// (ST-08: a server that can never apply the configuration must not cost a task every minute).
func retryWait(tries int) time.Duration {
	d := retryAfter
	for i := 1; i < tries && d < maxRetryAfter; i++ {
		d *= 2
	}
	if d > maxRetryAfter {
		d = maxRetryAfter
	}
	return d
}
