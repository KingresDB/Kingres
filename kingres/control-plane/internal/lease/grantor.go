// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package lease implements the group leases of high availability (design
// ha-phase5.md, "Fencing by lease"): a server that runs the primary of a shard
// group must keep a lease granted by a majority of the cluster's servers, and
// stops its primary when it cannot. Two roles:
//
//   - the Grantor answers lease requests: it remembers one holder per group until
//     the lease has expired plus the safety margin, and persists that in its own
//     data directory, so that a restart cannot grant twice;
//   - the Manager (manager.go) is the holder side: it renews, fences and reports.
//
// Time. Only durations travel between servers. Every server measures with the
// monotonic clock of package clock; no wall-clock time is ever compared. The
// argument for safety, in the order of events, is in the README ("Leases and
// fencing"): a holder's lease is valid until roundStart+duration-margin (it
// stops its primary then), a grantor that granted at receipt time r>=roundStart
// refuses every other holder until r+duration+margin.
package lease

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clock"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
)

// GrantsFile is the name of the grantor's persisted state in its directory.
const GrantsFile = "grants.json"

// Request is the body of the internal call POST /lease/grant: the caller (named
// by its certificate, never by the body) asks for the lease of a group.
type Request struct {
	Group int32 `json:"group"`
	// DurationMs is the validity the caller wants, measured from the start of its
	// renewal round.
	DurationMs int64 `json:"durationMs"`
	// DryRun asks whether the lease would be granted now, without granting it (used
	// by tests and by the failover code of part 2 to wait for the old lease).
	DryRun bool `json:"dryRun,omitempty"`
	// TransferTo, when set, hands the lease of the group from the caller (which must be the
	// holder of record) to the named server for a fresh duration, with no instant in which the
	// group has no holder (Grantor.Transfer).
	TransferTo string `json:"transferTo,omitempty"`
	// Release deletes the grant of the group when the caller is its holder (Grantor.Release).
	Release bool `json:"release,omitempty"`
	// Epoch is the epoch of the data directory the lease is asked for (epoch.go; 0: none yet, or a server before 0.6.0).
	Epoch int64 `json:"epoch,omitempty"`
	// NoData asks for a lease that guards no data directory (the fence holder and the holder-to-be of a failover): the epochs do not decide it,
	// and nothing may be started or promoted under it.
	NoData bool `json:"noData,omitempty"`
	// Held says that the caller holds the lease of a majority at this epoch now: a grantor without a record of the group learns it from that.
	Held bool `json:"held,omitempty"`
	// Claim says that the caller takes a new epoch by an explicit decision (a promotion, a new group, the operator, a proven rollback).
	Claim bool `json:"claim,omitempty"`
}

// Reply is the answer of a grantor.
type Reply struct {
	Granted bool `json:"granted"`
	// Holder is the server that holds the lease at this grantor after the call.
	Holder string `json:"holder"`
	// WaitMs, when the lease was refused, is the time until this grantor would
	// grant it to another holder (a duration, never a time of day).
	WaitMs int64 `json:"waitMs,omitempty"`
	// Epoch and Owner are the record of the group at this grantor after the call; Blank says that it has none and may not give one.
	Epoch int64  `json:"epoch,omitempty"`
	Owner string `json:"owner,omitempty"`
	Blank bool   `json:"blank,omitempty"`
	// Records answers a question for AllGroups.
	Records []GroupRecord `json:"records,omitempty"`
	// RolledBack: this grantor found that its epochs are void and has none of the group yet.
	RolledBack bool `json:"rolledBack,omitempty"`
}

// Entry is one remembered grant, for the state call and the views.
type Entry struct {
	Group  int32  `json:"group"`
	Holder string `json:"holder"`
	// RemainingMs is the time until the lease expires (0 when it has, the safety
	// margin not included).
	RemainingMs int64 `json:"remainingMs"`
}

type grant struct {
	holder string
	// expiry is on the grantor's monotonic clock: receipt time plus the duration.
	expiry   time.Duration
	duration time.Duration
}

type persisted struct {
	Version int              `json:"version"`
	Grants  []persistedGrant `json:"grants"`
	Epochs  []GroupRecord    `json:"epochs,omitempty"`
	// Members is the list of servers this grantor was last told of by a change of the members.
	Members []string `json:"members,omitempty"`
	// Blank: this grantor was opened without a file and was not told that the cluster is new.
	Blank bool `json:"blank,omitempty"`
	// EpochFormat says that the file was written by a server that keeps epochs. A server before 0.6.0 drops it when it rewrites the file.
	EpochFormat int `json:"epochFormat,omitempty"`
	// RolledBack: such a rewrite was found, so the epochs from before it are void (rollback.go).
	RolledBack bool `json:"rolledBack,omitempty"`
}

type persistedGrant struct {
	Group      int32  `json:"group"`
	Holder     string `json:"holder"`
	DurationMs int64  `json:"durationMs"`
}

// Grantor grants leases. It is safe for concurrent use.
type Grantor struct {
	clk    clock.Clock
	margin time.Duration
	path   string

	mu     sync.Mutex
	grants map[int32]grant
	// epochs is the record of every group (epoch.go). It never goes down and is not removed by a release.
	epochs map[int32]EpochRecord
	blank  bool
	// rolledBack says that the cluster ran a version without epochs after some were taken; format is that of the file that was read.
	rolledBack bool
	format     int
	// told is the member list of the last change of the members; marker is the file, outside the lease directory, that says a grants file
	// was written once (so that a missing file is a lost one and not that of a server before 0.6.0).
	told   []string
	marker string
	// noEpochs switches the epoch rule off; only the model test sets it, to show that it finds the faults the rule closes.
	noEpochs bool
}

// NewGrantor opens the grantor whose state lives in dir (created when missing).
// Every grant found there is treated as if it had been made just now for its
// full duration: after a restart the grantor does not know how much of it had
// passed, and the safe assumption is none. It therefore refuses other holders
// for at most duration+margin after the restart, which is the longest a lease
// can still be alive.
func NewGrantor(clk clock.Clock, margin time.Duration, dir string) (*Grantor, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("lease: creating %s: %w", dir, err)
	}
	g := &Grantor{clk: clk, margin: margin, path: filepath.Join(dir, GrantsFile), grants: map[int32]grant{}, epochs: map[int32]EpochRecord{}}
	b, err := os.ReadFile(g.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		g.blank = true // until the records are handed to it (Learn), or until a holder is heard
		return g, nil
	case err != nil:
		return nil, fmt.Errorf("lease: reading the grants: %w", err)
	}
	var p persisted
	if err := json.Unmarshal(b, &p); err != nil || p.Version != 1 {
		// An unreadable file cannot be trusted either way. Refusing to start is
		// the only safe answer; an operator removes the file knowing that this
		// server then grants nothing for the next duration+margin only if she
		// also restarts the whole cluster; see the README.
		return nil, fmt.Errorf("lease: the grants file %s is not valid", g.path)
	}
	g.blank, g.told = p.Blank, p.Members
	g.rolledBack, g.format = p.RolledBack, p.EpochFormat
	for _, e := range p.Epochs {
		g.epochs[e.Group] = EpochRecord{Epoch: e.Epoch, Owner: e.Owner}
	}
	now := clk.Mono()
	for _, e := range p.Grants {
		d := time.Duration(e.DurationMs) * time.Millisecond
		g.grants[e.Group] = grant{holder: e.Holder, expiry: now + d, duration: d}
	}
	return g, nil
}

// Grant decides a plain request of holder for group (Decide without an epoch).
func (g *Grantor) Grant(group int32, holder string, duration time.Duration, dryRun bool) (Reply, error) {
	return g.Decide(holder, Request{Group: group, DryRun: dryRun}, duration)
}

// Decide answers a lease request of holder: one holder per group until its lease has run out, and, for a lease that guards a data directory,
// the epoch of the directory (epoch.go). What changes is on disk (file and directory flushed) before it is reported; a failure to
// persist refuses the request, because an unrecorded grant or epoch could be forgotten by a restart.
func (g *Grantor) Decide(holder string, req Request, duration time.Duration) (Reply, error) {
	group := req.Group
	if holder == "" || duration <= 0 {
		return Reply{}, errors.New("lease: a holder and a positive duration are required")
	}
	if group == AllGroups {
		return g.records(), nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clk.Mono()
	cur, have := g.grants[group]
	rec, known := g.epochs[group]
	reply := Reply{Holder: holder, Epoch: rec.Epoch, Owner: rec.Owner, Blank: g.blank && !known, RolledBack: g.rolledBack && rec.Epoch == 0}
	if have && cur.holder != holder {
		if until := cur.expiry + g.margin; now < until {
			reply.Holder, reply.WaitMs = cur.holder, (until-now).Milliseconds()+1
			return reply, nil
		}
	}
	judged := !req.NoData && !g.noEpochs
	if judged && !req.DryRun && !g.accepts(holder, req, rec, known) {
		reply.Holder = ""
		if have {
			reply.Holder = cur.holder
		}
		return reply, nil
	}
	reply.Granted = true
	if req.DryRun {
		return reply, nil
	}
	next := grant{holder: holder, expiry: now + duration, duration: duration}
	if have && cur.holder == holder {
		// A renewal never shortens what is persisted: the file's duration is what a
		// restarted grantor assumes is still running.
		if cur.duration > duration {
			next.duration = cur.duration
		}
		if cur.expiry > next.expiry {
			next.expiry = cur.expiry
		}
	}
	changed := !have || cur.holder != holder || cur.duration < next.duration
	record := judged && (!known || req.Epoch > rec.Epoch)
	g.grants[group] = next
	if record {
		g.epochs[group] = EpochRecord{Epoch: req.Epoch, Owner: holder}
		reply.Epoch, reply.Owner, reply.Blank = req.Epoch, holder, false
	}
	if changed || record {
		if err := g.persistLocked(); err != nil {
			if have {
				g.grants[group] = cur
			} else {
				delete(g.grants, group)
			}
			if record {
				if known {
					g.epochs[group] = rec
				} else {
					delete(g.epochs, group)
				}
			}
			return Reply{}, fmt.Errorf("lease: recording the grant: %w", err)
		}
	}
	return reply, nil
}

func (g *Grantor) persistLocked() error {
	p := persisted{Version: 1, Blank: g.blank, Members: g.told, EpochFormat: epochFormat, RolledBack: g.rolledBack}
	for grp, e := range g.epochs {
		p.Epochs = append(p.Epochs, GroupRecord{Group: grp, Epoch: e.Epoch, Owner: e.Owner})
	}
	sort.Slice(p.Epochs, func(i, j int) bool { return p.Epochs[i].Group < p.Epochs[j].Group })
	for grp, e := range g.grants {
		p.Grants = append(p.Grants, persistedGrant{Group: grp, Holder: e.holder, DurationMs: e.duration.Milliseconds()})
	}
	sort.Slice(p.Grants, func(i, j int) bool { return p.Grants[i].Group < p.Grants[j].Group })
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := pki.WriteFile(g.path, b, 0o600); err != nil {
		return err
	}
	return g.writeMarkerLocked()
}

// Snapshot lists the grants this server remembers.
func (g *Grantor) Snapshot() []Entry {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clk.Mono()
	out := make([]Entry, 0, len(g.grants))
	for grp, e := range g.grants {
		rem := (e.expiry - now).Milliseconds()
		if rem < 0 {
			rem = 0
		}
		out = append(out, Entry{Group: grp, Holder: e.holder, RemainingMs: rem})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Group < out[j].Group })
	return out
}
