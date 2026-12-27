// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/failover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// The way back of an old primary after a promotion that took an epoch and did not happen (ADR 0091). The old primary's server is held back,
// so it cannot read its catalog and takes neither /failover/state nor /failover/resume. The leader only tells it to look (retake); the
// server itself asks the owner of the epoch (unpromoted) and claims the group only when nothing was promoted.

const (
	callFailoverRetake     = "POST /failover/retake"
	callFailoverUnpromoted = "GET /failover/unpromoted"
)

// unpromotedLockWait is how long the question waits for the lifecycle lock: a server that is busy with it gives no answer.
const unpromotedLockWait = 5 * time.Second

// unpromotedFacts is one instance of the group on the server that is asked.
type unpromotedFacts struct {
	standby, running, inRecovery bool
	timeline                     int64
	system                       string
}

// judgeUnpromoted is the answer of a server from the facts of its instances of a group. adopted says that the lease manager holds the group
// for a promotion.
func judgeUnpromoted(adopted bool, instances []unpromotedFacts) failover.UnpromotedAnswer {
	out := failover.UnpromotedAnswer{Instances: len(instances)}
	if len(instances) == 0 {
		out.Reason = "no instance of the group"
		return out
	}
	for _, i := range instances {
		switch {
		case !i.standby:
			out.Reason = "the role file does not say standby"
		case !i.running:
			out.Reason = "the standby does not run"
		case !i.inRecovery:
			out.Reason = "the instance is out of recovery"
		case i.timeline <= 0 || i.system == "":
			out.Reason = "the timeline cannot be read"
		}
		if out.Reason != "" {
			return out
		}
		out.Timeline, out.SystemIdentifier = max(out.Timeline, i.timeline), i.system
	}
	if adopted {
		out.Reason = "a promotion of the group is under way"
		return out
	}
	out.Unpromoted = true
	return out
}

func handleFailoverUnpromoted(ctx context.Context, d *haDeps, group int32) (any, error) {
	if d.LeaseMgr == nil || d.Standby == nil || d.Svc == nil {
		return nil, notStarted
	}
	// Under the lock a promotion runs under: an answer given here is not overtaken by a promote call that passed its checks before.
	lctx, cancel := context.WithTimeout(ctx, unpromotedLockWait)
	defer cancel()
	unlock, err := d.Standby.agent.LockLifecycle(lctx)
	if err != nil {
		return nil, &internalapi.CallError{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "A create, remove, rebuild or promotion of a standby is running on this server."}
	}
	defer unlock()
	var facts []unpromotedFacts
	for _, li := range d.Svc.LocalInstances() {
		if li.Role.Group != group {
			continue
		}
		f := unpromotedFacts{standby: li.Role.IsStandby()}
		f.running, _ = d.Svc.Manager().Running(ctx, li.ID)
		if f.running {
			if c, err := d.Svc.InstanceConn(ctx, li.ID, "postgres"); err == nil {
				_ = c.QueryRow(ctx, `SELECT pg_is_in_recovery(),
						greatest(coalesce((SELECT received_tli FROM pg_stat_wal_receiver LIMIT 1), (SELECT timeline_id FROM pg_control_checkpoint())),
							(SELECT min_recovery_end_timeline FROM pg_control_recovery()))::bigint,
						(SELECT system_identifier::text FROM pg_control_system())`).Scan(&f.inRecovery, &f.timeline, &f.system)
				_ = c.Close(context.WithoutCancel(ctx))
			}
		}
		facts = append(facts, f)
	}
	_, _, adopted := d.LeaseMgr.Adopted(group)
	return judgeUnpromoted(adopted, facts), nil
}

// nothingPromoted says, from the answers of the servers, that the group may be given back to a primary of the given system and timeline. The
// owner of the epoch has to answer clearly, and a server that answers must not show a promoted or newer copy. Another server may be silent only
// when onlyOwner says that nobody else can have promoted; otherwise it may have been promoted by an earlier attempt and hold acknowledged writes.
func nothingPromoted(owner string, onlyOwner bool, system string, timeline int64, members []string, self string, ask func(server string) (failover.UnpromotedAnswer, error)) error {
	for _, s := range members {
		if s == self {
			continue
		}
		a, err := ask(s)
		if err != nil {
			if !onlyOwner && s != owner {
				return fmt.Errorf("%s gives no answer, and more than one epoch was taken since the primary here, so it may have been promoted: bring it back, or, only if it is lost for good, run kingresd -take-epoch on this server: %w", s, err)
			}
			if s == owner {
				return fmt.Errorf("%s, which asked for the epoch, gives no answer: bring it back, or, only if it is lost for good, run kingresd -take-epoch on this server: %w", s, err)
			}
			continue
		}
		if s != owner && a.Instances == 0 {
			continue
		}
		if !a.Unpromoted {
			return fmt.Errorf("%s does not show that nothing was promoted: %s", s, a.Reason)
		}
		if a.SystemIdentifier != system || a.Timeline > timeline {
			return fmt.Errorf("%s has timeline %d of system %s; the primary here has timeline %d of system %s", s, a.Timeline, a.SystemIdentifier, timeline, system)
		}
	}
	if owner == self {
		return errors.New("the epoch is this server's")
	}
	for _, s := range members {
		if s == owner {
			return nil
		}
	}
	return fmt.Errorf("%s, which asked for the epoch, is not a member", owner)
}

// handleFailoverRetake has this server, whose primary of the group is held back for the epoch of another, claim the group again when that
// server shows that nothing was promoted. It starts nothing and ends no hold: the lease rounds do, under a majority.
func handleFailoverRetake(ctx context.Context, d *haDeps, body []byte) (any, error) {
	var r failover.RetakeRequest
	if err := json.Unmarshal(body, &r); err != nil || r.Group <= 0 || r.Epoch <= 0 {
		return nil, badBody("a retake request")
	}
	if err := staleTerm(ctx, d, r.ExpectedTerm, false); err != nil {
		return nil, err
	}
	if d.LeaseMgr == nil || d.Svc == nil || d.MapFailover == nil {
		return nil, notStarted
	}
	li, ok := d.Svc.PrimaryOf(r.Group)
	if !ok {
		return nil, notFound("This server keeps no primary of the shard group.")
	}
	claimed, err := d.LeaseMgr.RetakeUnused(ctx, r.Group, r.Epoch, func(ctx context.Context, owner string, onlyOwner bool) error {
		cd, err := d.Svc.Manager().ControlData(ctx, li.ID)
		if err != nil {
			return err
		}
		timeline, err := controlTimeline(cd)
		if err != nil {
			return err
		}
		return nothingPromoted(owner, onlyOwner, strings.TrimSpace(cd["Database system identifier"]), timeline, d.LeaseMgr.Members(), d.ServerHost,
			func(server string) (failover.UnpromotedAnswer, error) {
				return d.MapFailover.peers.Unpromoted(ctx, server, r.Group)
			})
	})
	if err != nil {
		d.Log.Warn("failover: the group stays held back: it cannot be shown that nothing was promoted", "group", r.Group, "epoch", r.Epoch, "task", r.Task, "reason", err)
		return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "promotion_not_excluded", Message: "It cannot be shown that nothing was promoted: " + err.Error()}
	}
	if claimed {
		d.Log.Info("failover: nothing was promoted; this primary asks for the shard group again", "group", r.Group, "epoch", r.Epoch, "task", r.Task)
	}
	return struct{}{}, nil
}

func (p *foPeers) Retake(ctx context.Context, server string, r failover.RetakeRequest) error {
	return p.do(ctx, server, "POST", "/failover/retake", r, nil)
}

func (p *foPeers) Unpromoted(ctx context.Context, server string, group int32) (failover.UnpromotedAnswer, error) {
	var out failover.UnpromotedAnswer
	ctx, cancel := context.WithTimeout(ctx, 2*unpromotedLockWait)
	defer cancel()
	err := p.do(ctx, server, "GET", "/failover/unpromoted?group="+strconv.Itoa(int(group)), nil, &out)
	return out, err
}

// groupEpochs is what the repair on the leader reads: the record of every group as a majority of the members holds it.
func groupEpochs(fd *failoverDeps) func(context.Context) (map[int32]failover.GroupEpoch, error) {
	return func(ctx context.Context) (map[int32]failover.GroupEpoch, error) {
		d := fd.d
		if d == nil || d.LeaseMgr == nil {
			return nil, nil
		}
		recs, err := d.LeaseMgr.Records(ctx, d.LeaseMgr.Members())
		if err != nil {
			return nil, err
		}
		out := map[int32]failover.GroupEpoch{}
		for _, r := range recs {
			out[r.Group] = failover.GroupEpoch{Epoch: r.Epoch, Owner: r.Owner}
		}
		return out, nil
	}
}

// controlTimeline is the timeline of a primary's data directory from its control data: that of its last checkpoint, or the one its promotion
// wrote before the first checkpoint on it ("Min recovery ending loc's timeline", 0 otherwise), whichever is higher.
func controlTimeline(cd map[string]string) (int64, error) {
	t, err := strconv.ParseInt(strings.TrimSpace(cd["Latest checkpoint's TimeLineID"]), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("the timeline of the primary here cannot be read: %w", err)
	}
	if m, err := strconv.ParseInt(strings.TrimSpace(cd["Min recovery ending loc's timeline"]), 10, 64); err == nil {
		t = max(t, m)
	}
	return t, nil
}
