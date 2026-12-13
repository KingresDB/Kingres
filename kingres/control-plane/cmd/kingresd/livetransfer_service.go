// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The start service of the outgoing push (design section 27.14, S1 to S4): the implementation of livetransfer.OutService. It reads the cluster and the target, refuses
// in the order that the design fixes, writes the record in one transaction and submits the task; it never makes an object on a server itself.

// liveStartRecord is what the store writes for a start.
type liveStartRecord struct {
	Database        string
	ConnectionID    int64
	AdoptTables     []string
	TargetAddresses []string
	Acknowledge     []string
	Report          livetransfer.Report
	Pin             livePin
	Baseline        liveBaseline
	Tables          []livetransfer.Table
	MaxOutDays      int
	// MaxActive is liveTransfer.maxActive: the store counts the active transfers again in the transaction of the insert, under a lock, so that two starts at the same
	// moment cannot both pass (review N12).
	MaxActive int
	By        livetransfer.Actor
}

// liveOutStore is the records side of the service (SQL over the system database).
type liveOutStore interface {
	List(ctx context.Context) ([]livetransfer.Summary, error)
	Get(ctx context.Context, id int64) (livetransfer.Summary, error)
	// IsTarget says whether the connection exists and is of purpose target.
	IsTarget(ctx context.Context, id int64) (bool, error)
	// Active is the number of transfers in an active state.
	Active(ctx context.Context) (int, error)
	// Insert writes the record in the state ready and its tables in one transaction; livetransfer.ErrActive when the database has an active transfer.
	Insert(ctx context.Context, r liveStartRecord) (int64, error)
	// Move changes the state only from the given one, and says whether it did.
	Move(ctx context.Context, id int64, from, to, detail string) (bool, error)
	// Recheck reads what the recheck of the prepare task compares with.
	Recheck(ctx context.Context, id int64) (liveRecheck, error)
}

// liveRecheck is the stored request of a transfer.
type liveRecheck struct {
	Database        string
	ConnectionID    int64
	State           string
	AdoptTables     []string
	TargetAddresses []string
	Acknowledge     []string
	Digest          string
	Pin             *livePin
	Baseline        *liveBaseline
}

// liveStartWorld is what the service reads of the cluster.
type liveStartWorld interface {
	Cluster(ctx context.Context, db string) (liveCluster, error)
	Pinned(ctx context.Context, db string, p livePin) (liveCluster, error)
	Baseline(ctx context.Context, db string, c liveCluster) (liveBaseline, error)
	Observe(ctx context.Context, db string, c liveCluster) (liveBaseline, error)
}

// liveOutService implements livetransfer.OutService.
type liveOutService struct {
	store liveOutStore
	world liveStartWorld
	feed  interface {
		Report(ctx context.Context, req livetransfer.StartRequest) (livetransfer.Report, error)
	}
	settings func(ctx context.Context) (api.LiveTransferSettings, error)
	// submit starts a task of a transfer (Ops.StartTask).
	submit func(ctx context.Context, kind string, id int64, in livetransfer.TaskInput, actor string) error
	// open makes the run of a transfer (the factory), for the rotation.
	open func(ctx context.Context, id int64) (*livetransfer.OutRun, error)
	// changed tells the scheduler that a transfer began (the keeper job is gated on active transfers).
	changed func()
	// unmarkRotated takes back the mark "rotated after the copy" of a transfer whose rotation by hand left an older role, so that the keeper drops it (nil: not kept).
	unmarkRotated func(ctx context.Context, id int64) error
	// sequences keeps the result of a setting of the sequences in the record (nil: not kept).
	sequences livetransfer.SequencesRecorder

	// log is the logger of the service (nil: the default logger).
	log *slog.Logger

	rotMu sync.Mutex
}

var _ livetransfer.OutService = (*liveOutService)(nil)

// List implements OutService.
func (s *liveOutService) List(ctx context.Context) ([]livetransfer.Summary, error) {
	return s.store.List(ctx)
}

// Get implements OutService.
func (s *liveOutService) Get(ctx context.Context, id int64) (livetransfer.Summary, error) {
	return s.store.Get(ctx, id)
}

// Start implements OutService; the order of the refusals is S1 of the design.
func (s *liveOutService) Start(ctx context.Context, by livetransfer.Actor, req livetransfer.StartRequest) (livetransfer.Summary, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if !set.Enabled {
		return livetransfer.Summary{}, problem.New(problem.UnsupportedOp, "Live transfer is switched off; turn on liveTransfer.enabled first.")
	}
	// (1) the connection.
	ok, err := s.store.IsTarget(ctx, req.ConnectionID)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if !ok {
		return livetransfer.Summary{}, livetransfer.ErrNoConnection
	}
	// (2) the plan: a table that the cluster cannot place is refused here, by name.
	c, err := s.world.Cluster(ctx, req.Database)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if len(c.Tables) == 0 {
		return livetransfer.Summary{}, problem.New(problem.UnsupportedOp, "The database has no table to carry.")
	}
	// (3) the report, (4) its blockers.
	rep, err := s.feed.Report(ctx, req)
	var nr *ErrTargetNotReady
	switch {
	case errors.As(err, &nr):
		return livetransfer.Summary{}, &livetransfer.PreflightError{Report: livetransfer.Report{Items: []livetransfer.Item{{ID: livetransfer.ItemTargetVersion, Severity: livetransfer.Blocker,
			Subject: "target", Detail: "the login cannot be used: " + nr.Code}}}}
	case err != nil:
		return livetransfer.Summary{}, err
	}
	if !rep.CanStart {
		return livetransfer.Summary{}, &livetransfer.PreflightError{Report: rep}
	}
	// What was reported is what is pinned: a cluster that changed between the two readings is a stale report.
	again, err := s.world.Cluster(ctx, req.Database)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if !reflect.DeepEqual(c.Pin(), again.Pin()) {
		return livetransfer.Summary{}, livetransfer.ErrStale
	}
	base, err := s.world.Baseline(ctx, req.Database, c)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	// (5) the number of transfers.
	n, err := s.store.Active(ctx)
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if n >= set.MaxActive {
		return livetransfer.Summary{}, problem.New(problem.TransferInProgress, fmt.Sprintf("%d transfer(s) are active, and liveTransfer.maxActive is %d.", n, set.MaxActive))
	}
	// (6) the record; the unique index has the last word.
	ack := req.Acknowledge
	if ack == nil {
		ack = []string{}
	}
	adopt := req.AdoptTables
	if adopt == nil {
		adopt = []string{}
	}
	id, err := s.store.Insert(ctx, liveStartRecord{Database: req.Database, ConnectionID: req.ConnectionID, AdoptTables: adopt, TargetAddresses: req.TargetAddresses, Acknowledge: ack, Report: rep,
		Pin: c.Pin(), Baseline: base, Tables: c.Tables, MaxOutDays: set.MaxOutDays, MaxActive: set.MaxActive, By: by})
	var ma *maxActiveError
	if errors.As(err, &ma) {
		return livetransfer.Summary{}, problem.New(problem.TransferInProgress, fmt.Sprintf("%d transfer(s) are active, and liveTransfer.maxActive is %d.", ma.Active, set.MaxActive))
	}
	if err != nil {
		return livetransfer.Summary{}, err
	}
	if s.changed != nil {
		s.changed()
	}
	if err := s.submit(ctx, livetransfer.KindOutPrepare, id, livetransfer.TaskInput{TransferID: id}, by.Name); err != nil {
		// Nothing was made on any server yet.
		_, _ = s.store.Move(context.WithoutCancel(ctx), id, livetransfer.StateReady, livetransfer.StateFailed, "task_not_started")
		return livetransfer.Summary{}, err
	}
	return s.store.Get(ctx, id)
}

// Abandon implements OutService (S3). The state is read, then moved conditionally; a state that changed under the call is read once more.
func (s *liveOutService) Abandon(ctx context.Context, id int64, req livetransfer.AbandonRequest) (livetransfer.Summary, error) {
	for attempt := 0; ; attempt++ {
		cur, err := s.store.Get(ctx, id)
		if err != nil {
			return cur, err
		}
		if cur.State == livetransfer.StateAbandoning {
			// A repeated abandon goes on where the last one stopped (review N2): the teardown is idempotent. While a task of the transfer still runs, the answer is ErrBusy.
			if err := s.submit(ctx, livetransfer.KindAbandon, id, livetransfer.TaskInput{TransferID: id, RemoveTargetTables: req.RemoveTargetTables, DropUntrackedSlots: req.DropUntrackedSlots, TargetGone: req.TargetGone}, "system"); err != nil {
				return cur, err
			}
			return s.store.Get(ctx, id)
		}
		for _, e := range livetransfer.EndStates {
			if cur.State == e {
				return cur, livetransfer.ErrEnded
			}
		}
		moved, err := s.store.Move(ctx, id, cur.State, livetransfer.StateAbandoning, "")
		if err != nil {
			return cur, err
		}
		if !moved {
			if attempt == 0 {
				continue
			}
			return cur, problem.New(problem.Conflict, "The state of the transfer keeps changing; try again.")
		}
		if err := s.submit(ctx, livetransfer.KindAbandon, id, livetransfer.TaskInput{TransferID: id, RemoveTargetTables: req.RemoveTargetTables, DropUntrackedSlots: req.DropUntrackedSlots, TargetGone: req.TargetGone}, "system"); err != nil {
			// No task, so no one would tear the transfer down: it goes back to the state it was in, and the call can be made again.
			_, _ = s.store.Move(context.WithoutCancel(ctx), id, livetransfer.StateAbandoning, cur.State, "")
			return cur, err
		}
		return s.store.Get(ctx, id)
	}
}

// RotateSecret implements OutService: the rotation of the replication password by hand (27.14).
func (s *liveOutService) RotateSecret(ctx context.Context, id int64) (livetransfer.Summary, error) {
	cur, err := s.store.Get(ctx, id)
	if err != nil {
		return cur, err
	}
	if cur.State != livetransfer.StateCopying && cur.State != livetransfer.StateStreaming {
		return cur, livetransfer.ErrNotRotatable
	}
	s.rotMu.Lock()
	defer s.rotMu.Unlock()
	run, err := s.open(ctx, id)
	if err != nil {
		return cur, rotationRefusal(err)
	}
	defer func() {
		if c, ok := run.Target.(interface{ Close(context.Context) }); ok {
			c.Close(context.WithoutCancel(ctx))
		}
	}()
	if err := run.Rotate(ctx); err != nil {
		if errors.Is(err, livetransfer.ErrOldRoleStays) && s.unmarkRotated != nil {
			// the rotation is complete in the record; the keeper finishes the removal of the older role on its next passes
			_ = s.clearRotatedMark(ctx, id) // logged inside
		}
		return cur, rotationRefusal(err)
	}
	return s.store.Get(ctx, id)
}

// Recheck is the step prepare.recheck (S4): the report of the stored request is built again and compared with the stored digest, and the baseline with the world now.
// A difference ends the transfer as failed with preflight_stale; nothing was made yet.
func (s *liveOutService) Recheck(ctx context.Context, id int64) error {
	rc, err := s.store.Recheck(ctx, id)
	if err != nil {
		return err
	}
	if rc.State != livetransfer.StateReady && rc.State != livetransfer.StatePreparing {
		return problem.New(problem.Conflict, "The transfer is not waiting to prepare.")
	}
	// stale ends the transfer. why is made of codes and of names of this cluster, never of a text of another server: the log and the message of the task say which
	// fact made the report stale, so that the administrator knows what to look at before starting again.
	stale := func(why string) error {
		lg := s.log
		if lg == nil {
			lg = slog.Default()
		}
		lg.Warn("the recheck of a live transfer found the report stale", "transfer", id, "why", why)
		// The state is ready (first run) or preparing (a run that is repeated): nothing exists on any server before the roles are made.
		_, _ = s.store.Move(context.WithoutCancel(ctx), id, rc.State, livetransfer.StateFailed, "preflight_stale")
		return problem.New(problem.PreflightStale, "The facts changed since the transfer was started ("+why+"); start it again.")
	}
	rep, err := s.feed.Report(ctx, livetransfer.StartRequest{Database: rc.Database, ConnectionID: rc.ConnectionID, AdoptTables: rc.AdoptTables, TargetAddresses: rc.TargetAddresses, Acknowledge: rc.Acknowledge, Digest: rc.Digest})
	switch {
	case errors.Is(err, livetransfer.ErrStale):
		return stale("report: the facts of the report differ from the stored digest")
	case err != nil:
		return err
	case !rep.CanStart:
		var ids []string
		for _, it := range rep.Items {
			if it.Severity == livetransfer.Blocker || (it.Severity == livetransfer.Acknowledge && !it.Given) {
				ids = append(ids, it.ID)
			}
		}
		sort.Strings(ids)
		return stale("blocked: " + strings.Join(ids, ", "))
	}
	if rc.Pin == nil {
		return stale("no_pin")
	}
	if rc.Baseline == nil {
		return stale("no_baseline")
	}
	c, err := s.world.Pinned(ctx, rc.Database, *rc.Pin)
	if err != nil {
		return err
	}
	now, err := s.world.Observe(ctx, rc.Database, c)
	if err != nil {
		return err
	}
	if ch := rc.Baseline.changedTables(now); len(ch) > 0 {
		return stale("structure: " + strings.Join(ch, ", "))
	}
	// Only the primaries are compared here: nothing is made on any server yet, the prepare takes the instances of the moment, and a standby that is not running for a
	// moment (every server was restarted while a secret paused the transfer) must not end a transfer that waited for its key (ADR 0077).
	if gs := rc.Baseline.changedForPrepare(now); len(gs) > 0 {
		return stale("instances of group: " + strings.Join(gs, ", "))
	}
	return nil
}

// PrepareFailed ends a transfer whose prepare failed for a reason that is not about a secret (review N1): the roles, publications and slots that were made are
// removed by the janitor, which looks after every ended transfer, and the person starts again after fixing what the detail says.
func (s *liveOutService) PrepareFailed(ctx context.Context, id int64, step livetransfer.StepID, cause error) {
	cur, err := s.store.Get(ctx, id)
	if err != nil || (cur.State != livetransfer.StateReady && cur.State != livetransfer.StatePreparing) {
		return
	}
	detail := "prepare_failed: " + string(step)
	var le *livetransfer.PrepareLeftError
	if errors.As(cause, &le) && len(le.Left) > 0 {
		names := le.Left
		more := ""
		if len(names) > 10 {
			names, more = names[:10], fmt.Sprintf(" and %d more", len(le.Left)-10)
		}
		detail += "; made on the target and not removed: " + strings.Join(names, ", ") + more
	}
	_, _ = s.store.Move(context.WithoutCancel(ctx), id, cur.State, livetransfer.StateFailed, detail)
}

// SetSequences implements OutService (review F4): the setting of the sequences of the target by hand, the step to make before the application is switched over. The
// result is kept in the record like the keeper's.
func (s *liveOutService) SetSequences(ctx context.Context, id int64) (livetransfer.Summary, livetransfer.SyncResult, time.Time, error) {
	var res livetransfer.SyncResult
	cur, err := s.store.Get(ctx, id)
	if err != nil {
		return cur, res, time.Time{}, err
	}
	if cur.State != livetransfer.StateCopying && cur.State != livetransfer.StateStreaming {
		return cur, res, time.Time{}, livetransfer.ErrSequencesNotNow
	}
	run, err := s.open(ctx, id)
	if err != nil {
		return cur, res, time.Time{}, rotationRefusal(err)
	}
	defer livetransfer.CloseTarget(ctx, run)
	at := time.Now().UTC()
	// a group or a target that hangs must not hold the request for ever: the same deadline as the keeper's (fourth review G7)
	sctx, cancel := context.WithTimeout(ctx, livetransfer.SequenceDeadline)
	defer cancel()
	res, err = run.SyncSequences(sctx)
	if s.sequences != nil {
		_ = s.sequences.RecordSequences(context.WithoutCancel(ctx), id, at, res, err)
	}
	if err != nil && len(res.Failed()) == 0 {
		return cur, res, at, rotationRefusal(err)
	}
	cur, _ = s.store.Get(ctx, id)
	return cur, res, at, nil
}

// rotationRefusal turns what a rotation met into a reason that the client can read (review N11): a secret that cannot be used, a target that answered with a code, a
// group that did not answer. Anything else is passed on.
func rotationRefusal(err error) error {
	var te *livetransfer.TargetError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, livetransfer.ErrNotFound), errors.Is(err, livetransfer.ErrNotRotatable), errors.Is(err, livetransfer.ErrSequencesNotNow), errors.Is(err, livetransfer.ErrRotationStale),
		errors.Is(err, livetransfer.ErrOldRoleRemoved), errors.Is(err, livetransfer.ErrOldRoleStays), errors.Is(err, livetransfer.ErrTargetUnreachable), errors.Is(err, livetransfer.ErrBusy):
		return err
	case livetransfer.CredentialDetail(err) != "":
		return &livetransfer.RefusedError{Reason: "a secret of the transfer cannot be used (" + livetransfer.CredentialDetail(err) + ")"}
	case errors.As(err, &te):
		return &livetransfer.RefusedError{Reason: "the target answered with the code " + te.Code}
	case strings.HasPrefix(err.Error(), "group "):
		return &livetransfer.RefusedError{Reason: err.Error()}
	}
	return err
}

// maxActiveError is the refusal of the insert when the active transfers reached liveTransfer.maxActive in the meantime.
type maxActiveError struct{ Active int }

func (e *maxActiveError) Error() string { return "livetransfer: maxActive reached" }

// unmarkTimeout bounds the clear of the mark after a rotation by hand left an older role (a hung database must not hold the request).
var unmarkTimeout = 10 * time.Second

// clearRotatedMark takes the mark "rotated after the copy" back so that the keeper drops the older role. The call outlives a cancelled request but is bounded; a failure is
// logged, because the answer to the caller says that the older role is removed at the next pass, which is true only when the mark is cleared.
func (s *liveOutService) clearRotatedMark(ctx context.Context, id int64) error {
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unmarkTimeout)
	defer cancel()
	err := s.unmarkRotated(uctx, id)
	if err != nil {
		slog.Warn("kingres: the mark of the rotation after the copy was not cleared; the older replication role stays until the next rotation or an abandon", "transfer", id, "error", err)
	}
	return err
}
