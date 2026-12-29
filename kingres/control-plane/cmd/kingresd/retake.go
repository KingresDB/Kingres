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

// unpromotedQuery asks a standby what it is: whether it is in recovery, the timeline it receives (or has checkpointed), the timeline that a
// promotion wrote before the first checkpoint on it (0 otherwise), and its system.
const unpromotedQuery = `SELECT pg_is_in_recovery(),
	coalesce((SELECT received_tli FROM pg_stat_wal_receiver LIMIT 1), (SELECT timeline_id FROM pg_control_checkpoint()))::bigint,
	(SELECT min_recovery_end_timeline FROM pg_control_recovery())::bigint,
	(SELECT system_identifier::text FROM pg_control_system())`

// unpromotedInstance is an instance of the group on this server, as its role file and the process manager know it.
type unpromotedInstance struct {
	id               int
	standby, running bool
}

// unpromotedSource is what the answer to GET /failover/unpromoted is made from (a test stands in for the server).
type unpromotedSource struct {
	lock      func(context.Context) (func(), error)               // the lifecycle lock of the standby agent
	instances func(context.Context) ([]unpromotedInstance, error) // all of the group, or an error
	query     func(ctx context.Context, id int) (inRecovery bool, timeline, promotedTimeline int64, system string, err error)
	adopted   func() bool
}

func answerUnpromoted(ctx context.Context, src unpromotedSource) (failover.UnpromotedAnswer, error) {
	// Under the lock a promotion runs under: an answer given here is not overtaken by a promote call that passed its checks before.
	lctx, cancel := context.WithTimeout(ctx, unpromotedLockWait)
	defer cancel()
	unlock, err := src.lock(lctx)
	if err != nil {
		return failover.UnpromotedAnswer{}, &internalapi.CallError{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "A create, remove, rebuild or promotion of a standby is running on this server."}
	}
	defer unlock()
	var facts []unpromotedFacts
	instances, err := src.instances(ctx)
	if err != nil {
		return failover.UnpromotedAnswer{}, &internalapi.CallError{Status: http.StatusServiceUnavailable, Code: "unavailable", Message: "The instances of this server are not all known: " + err.Error()}
	}
	for _, i := range instances {
		f := unpromotedFacts{standby: i.standby, running: i.running}
		if f.running {
			inRecovery, timeline, promoted, system, err := src.query(ctx, i.id)
			if err == nil {
				f.inRecovery, f.timeline, f.system = inRecovery, max(timeline, promoted), system
			}
		}
		facts = append(facts, f)
	}
	return judgeUnpromoted(src.adopted(), facts), nil
}

func handleFailoverUnpromoted(ctx context.Context, d *haDeps, group int32) (any, error) {
	if d.LeaseMgr == nil || d.Standby == nil || d.Svc == nil {
		return nil, notStarted
	}
	return answerUnpromoted(ctx, unpromotedSource{
		lock: d.Standby.agent.LockLifecycle,
		instances: func(ctx context.Context) ([]unpromotedInstance, error) {
			all, err := d.Svc.AllLocalInstances()
			if err != nil {
				return nil, err
			}
			var out []unpromotedInstance
			for _, li := range all {
				if li.Role.Group != group {
					continue
				}
				running, _ := d.Svc.Manager().Running(ctx, li.ID)
				out = append(out, unpromotedInstance{id: li.ID, standby: li.Role.IsStandby(), running: running})
			}
			return out, nil
		},
		query: func(ctx context.Context, id int) (inRecovery bool, timeline, promoted int64, system string, err error) {
			c, err := d.Svc.InstanceConn(ctx, id, "postgres")
			if err != nil {
				return false, 0, 0, "", err
			}
			defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
			err = c.QueryRow(ctx, unpromotedQuery).Scan(&inRecovery, &timeline, &promoted, &system)
			return inRecovery, timeline, promoted, system, err
		},
		adopted: func() bool { _, _, a := d.LeaseMgr.Adopted(group); return a },
	})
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
				return fmt.Errorf("%s gives no answer, and every server must answer before this one takes the group back, because the silent one may have been promoted: bring it back, or remove it from the cluster; only if neither is possible and it is lost for good, run kingresd -take-epoch on this server: %w", s, err)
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

// retakeSource is what POST /failover/retake works with (a test stands in for the server).
type retakeSource struct {
	// endOwn ends the mark of a hand-over when the epoch is still this server's own.
	endOwn       func(ctx context.Context, group int32, epoch int64) (bool, error)
	retakeUnused func(ctx context.Context, group int32, epoch int64, unused func(ctx context.Context, owner string, onlyOwner bool) error) (bool, error)
	controlData  func(context.Context) (map[string]string, error) // of the held primary
	members      func() []string
	self         string
	ask          func(ctx context.Context, server string, group int32) (failover.UnpromotedAnswer, error)
}

// retakeHeld claims the group again for the held primary of this server when the servers show that nothing was promoted.
func retakeHeld(ctx context.Context, src retakeSource, r failover.RetakeRequest) (bool, error) {
	return src.retakeUnused(ctx, r.Group, r.Epoch, func(ctx context.Context, owner string, onlyOwner bool) error {
		cd, err := src.controlData(ctx)
		if err != nil {
			return err
		}
		timeline, err := controlTimeline(cd)
		if err != nil {
			return err
		}
		return nothingPromoted(owner, onlyOwner, strings.TrimSpace(cd["Database system identifier"]), timeline, src.members(), src.self,
			func(server string) (failover.UnpromotedAnswer, error) { return src.ask(ctx, server, r.Group) })
	})
}

// retakeGroup has the held primary of this server ask for the group again: when the epoch is this server's own, a hand-over whose candidate took none left its
// mark here, and it is ended (ended); otherwise the group is claimed as retakeHeld says (claimed).
func retakeGroup(ctx context.Context, src retakeSource, r failover.RetakeRequest) (ended, claimed bool, err error) {
	if ended, err = src.endOwn(ctx, r.Group, r.Epoch); err != nil {
		return false, false, fmt.Errorf("the hand-over cannot be ended: %w", err)
	}
	if ended {
		return true, false, nil
	}
	claimed, err = retakeHeld(ctx, src, r)
	return false, claimed, err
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
	ended, claimed, err := retakeGroup(ctx, retakeSource{
		endOwn:       d.LeaseMgr.EndOwnHandOver,
		retakeUnused: d.LeaseMgr.RetakeUnused,
		controlData:  func(ctx context.Context) (map[string]string, error) { return d.Svc.Manager().ControlData(ctx, li.ID) },
		members:      d.LeaseMgr.Members,
		self:         d.ServerHost,
		ask:          d.MapFailover.peers.Unpromoted,
	}, r)
	if err != nil {
		d.Log.Warn("failover: the group stays held back: it cannot be shown that nothing was promoted", "group", r.Group, "epoch", r.Epoch, "task", r.Task, "reason", err)
		return nil, &internalapi.CallError{Status: http.StatusConflict, Code: "promotion_not_excluded", Message: "It cannot be shown that nothing was promoted: " + err.Error()}
	}
	if ended {
		d.Log.Info("failover: no server took a newer epoch; this primary asks for the shard group again", "group", r.Group, "epoch", r.Epoch, "task", r.Task)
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
		d := fd.get()
		if d == nil {
			return nil, errNotReady
		}
		if d.LeaseMgr == nil {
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
