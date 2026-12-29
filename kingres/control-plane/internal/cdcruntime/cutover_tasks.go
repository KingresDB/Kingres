// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdccutover"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcnative"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The four tasks of the cutover (design section 6 and 18): cdc.cutover.plan, cdc.cutover, cdc.finish and cdc.cutover.cancel. Everything a step does is idempotent, so a task that
// the engine runs again after a failure or a change of leader finds its work done.

// CutRecords is what the cutover needs of the records beyond RunRecords.
type CutRecords interface {
	OpenCutover(ctx context.Context, mirrorID int64) (cdcstore.Cutover, error)
	PutPlan(ctx context.Context, mirrorID int64, plan json.RawMessage, digest string, by cdcstore.Actor) error
	UpdateCutover(ctx context.Context, mirrorID int64, u cdcstore.CutoverUpdate) error
	CutoverEnds(ctx context.Context, mirrorID int64, phase, code string) error
	SetTablesReleased(ctx context.Context, mirrorID int64) error
	ListObjects(ctx context.Context, mirrorID int64, kind string) ([]cdcstore.Object, error)
	LeaveObjects(ctx context.Context, mirrorID int64) error
	RecordProgress(ctx context.Context, id int64, seq int64, position json.RawMessage) error
	PutObject(ctx context.Context, id int64, side, kind, name, state string) error
}

// LevelPoll is how often the proof of the level reads the progress row and the stream; AliveGrace is how old the last item of the stream may be for the stream to count as alive.
var (
	LevelPoll  = 500 * time.Millisecond
	AliveGrace = 45 * time.Second
)

func (d *Driver) settings(ctx context.Context) cdcsettings.Settings {
	if d.Settings != nil {
		if s, err := d.Settings(ctx); err == nil {
			return s
		}
	}
	return cdcsettings.Defaults()
}

// cutProblem turns the error of the pure cutover package into the answer with its code.
func cutProblem(err error) error {
	var ce *cdccutover.Error
	if errors.As(err, &ce) {
		return problem.New(problem.Code(ce.Code), strings.TrimSpace(ce.Detail))
	}
	return err
}

func (d *Driver) cut() error {
	if d.Run == nil || d.Cut == nil || d.Target == nil {
		return problem.New(problem.RunnerUnavailable, "The cutover is not wired into this server.")
	}
	return nil
}

// cutMirror loads the mirror and its source for a cutover task.
func (d *Driver) cutMirror(ctx context.Context, in TaskInput) (cdcstore.Mirror, cdcstore.Source, error) {
	if err := d.cut(); err != nil {
		return cdcstore.Mirror{}, cdcstore.Source{}, err
	}
	m, err := d.Run.GetMirror(ctx, in.MirrorID)
	if err != nil {
		return m, cdcstore.Source{}, err
	}
	s, err := d.Run.GetSource(ctx, m.SourceID)
	if err != nil {
		return m, s, err
	}
	if s.Kind != "postgres" && d.CutSource == nil && !(debeziumKind(s.Kind) && d.Observer != nil && d.Dbz != nil) {
		return m, s, problem.New(problem.RunnerUnavailable, "The cutover of the "+s.Kind+" kind is not built into this server yet.")
	}
	return m, s, nil
}

func (d *Driver) openCutSource(ctx context.Context, m cdcstore.Mirror, s cdcstore.Source) (CutoverSource, error) {
	if d.CutSource != nil {
		return d.CutSource(ctx, m, s)
	}
	if debeziumKind(s.Kind) {
		return d.dbzCutSource(m, s)
	}
	if d.Sources == nil {
		return nil, problem.New(problem.RunnerUnavailable, "The native reader of mirrors is not wired into this server.")
	}
	dl, err := d.Sources.Dialer(ctx, m)
	if err != nil {
		return nil, err
	}
	q, err := dl.Query(ctx)
	if err != nil {
		return nil, fmt.Errorf("the source: %w", err)
	}
	return &pgCutoverSource{c: q, mirror: m.ID}, nil
}

func samePK(key, cols []string) bool {
	if len(key) == 0 || len(key) != len(cols) {
		return false
	}
	a, b := append([]string(nil), key...), append([]string(nil), cols...)
	sort.Strings(a)
	sort.Strings(b)
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- the plan ------------------------------------------------------------------------------------------------------------------------------------------------------------

// cutPlan is the plan with the decisions it was made from (the execution reads the same decisions again from a fresh catalog).
type cutPlan struct {
	Plan   cdccutover.Plan
	Seqs   []seqDecision
	FKs    []cdccutover.FKDecision
	Cat    SourceCatalog
	Recs   []cdcstore.TableRecord
	ByName map[string]cdcstore.TableRecord
}

type seqDecision struct {
	Seq  SourceSeq
	Disp cdccutover.Disposition
}

func (d *Driver) makePlan(ctx context.Context, m cdcstore.Mirror, src CutoverSource, owner string) (*cutPlan, error) {
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	cat, err := src.Catalog(ctx, recs)
	if err != nil {
		return nil, err
	}
	set := d.settings(ctx)
	margin := set.Int("cutover.sequenceMargin")
	p := &cutPlan{Cat: cat, Recs: recs, ByName: map[string]cdcstore.TableRecord{}}
	p.Plan = cdccutover.Plan{MirrorID: m.ID, Kind: src.Kind(), QuietSeconds: int(set.Int("cutover.quietSeconds")), Margin: margin, Owner: owner,
		WritersHowTo: cdccutover.WritersHowTo(src.Kind()), NotCarried: cat.NotCarried, DefaultsPlanned: true,
		GeneratedNotCarried: cat.Generated, GeneratedPlanned: true}
	byQuiet := false
	if q, ok := src.(QuietWindowSource); ok && q.ByQuietWindow() {
		byQuiet = true
		p.Plan.ByQuietWindow = true
	}
	for _, r := range recs {
		p.ByName[srcName(r)] = r
		pt := cdccutover.PlanTable{Name: srcName(r), Excluded: r.State == "excluded", Verify: cdccutover.RaiseVerification(cdcmap.LevelKeys, byQuiet), CannotSee: cdccutover.CannotSee(cdccutover.RaiseVerification(cdcmap.LevelKeys, byQuiet)), EstimatedBytes: cat.Bytes[srcName(r)]}
		if r.State == "released" {
			continue
		}
		// a column that does not come cannot be compared: it is named, acknowledged, and left out (the other kinds keep it in the comparison, which then decides)
		for _, c := range cat.Shapes[srcName(r)].Columns {
			if c.NotCarried {
				pt.NotCompared = append(pt.NotCompared, c.Name)
			}
		}
		p.Plan.Tables = append(p.Plan.Tables, pt)
	}
	nullable, err := d.nullableSequenceColumns(ctx, m, p)
	if err != nil {
		return nil, err
	}
	for _, sq := range cat.Sequences {
		sq.Nullable = nullable[sq.Table+"|"+sq.Column]
		disp, why := cdccutover.ClassifySequence(sq.SourceSequence)
		ps := cdccutover.PlanSequence{Name: sq.Name, Disposition: disp, Reason: why, Value: sq.LastUsed()}
		if disp == cdccutover.DispReported {
			ps.NeedsAck = cdccutover.SkipAck(sq.Name)
		} else if _, err := cdccutover.SequenceValue(sq.LastUsed(), nil, margin, sq.ColType); err != nil {
			return nil, cutProblem(err)
		}
		p.Seqs = append(p.Seqs, seqDecision{sq, disp})
		p.Plan.Sequences = append(p.Plan.Sequences, ps)
		// the default is lost with the identity: say so (planDefaults leaves these columns to this line)
		if rec, ok := p.ByName[sq.Table]; ok && why == "nullable_column" && rec.State != "excluded" && rec.State != "released" {
			p.Plan.NotCarried = append(p.Plan.NotCarried, defaultNote(sq.Table, sq.Column, "next value of "+sq.Name, "the column takes NULL, so it cannot be made an identity column; make the sequence and the default by hand"))
		}
	}
	fkc := cdccutover.FKContext{Kind: src.Kind(),
		Mirrored:     func(t string) bool { _, ok := cat.Shapes[t]; return ok },
		IsPrimaryKey: func(t string, cols []string) bool { return samePK(cat.Shapes[t].Key, cols) },
		RouterAccepts: func(fk cdccutover.SourceFK) bool {
			return routerAcceptsFK(fk, p.ByName[fk.Table], p.ByName[fk.RefTable], cat.Shapes[fk.Table], cat.Shapes[fk.RefTable])
		}}
	for _, fk := range cat.FKs {
		dec := cdccutover.ClassifyFK(fk, fkc)
		p.FKs = append(p.FKs, dec)
		p.Plan.FKs = append(p.Plan.FKs, cdccutover.PlanFK{Name: fk.Name, Disposition: dec.Disposition, Validate: dec.Validate && dec.Disposition == cdccutover.FKCreate, NeedsAck: dec.NeedsAck})
	}
	if err := d.planDefaults(ctx, m, p); err != nil {
		return nil, err
	}
	if err := p.Plan.Normalize(); err != nil {
		return nil, err
	}
	return p, nil
}

// cutoverPlan is cdc.cutover.plan: a read-only task that reads the catalogs and stores the plan with its digest.
func (d *Driver) cutoverPlan(ctx context.Context, in TaskInput) error {
	m, s, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if err := cutProblemOf(cdccutover.Allowed(cdccutover.State(m.State), cdccutover.ReqPlan)); err != nil {
		return err
	}
	if cdccutover.State(m.State) != cdccutover.Streaming {
		return problem.New(problem.CutoverNotReady, "The mirror is "+m.State+"; a plan is made while it is streaming.")
	}
	src, err := d.openCutSource(ctx, m, s)
	if err != nil {
		return err
	}
	defer src.Close()
	p, err := d.makePlan(ctx, m, src, in.Owner)
	if err != nil {
		return err
	}
	if err := d.missingOnTarget(ctx, m, p.Recs, p.Cat); err != nil {
		return err
	}
	dg, err := p.Plan.Digest()
	if err != nil {
		return err
	}
	b, _ := json.Marshal(p.Plan)
	if err := d.Cut.PutPlan(ctx, m.ID, b, dg, cdcstore.Actor{Name: in.Owner}); err != nil {
		return cutStoreErr(err)
	}
	return d.audit("planCdcCutover", map[string]any{"mirrorId": m.ID, "digest": dg})
}

func cutProblemOf(err error) error {
	if err == nil {
		return nil
	}
	return cutProblem(err)
}

// cutStoreErr maps the refusal of the store to a problem with its code.
func cutStoreErr(err error) error {
	var se *cdcstore.Error
	if errors.As(err, &se) {
		return problem.New(problem.Code(se.Code), se.Detail)
	}
	return err
}

// ---- the request ---------------------------------------------------------------------------------------------------------------------------------------------------------

// cutOptions is what the request of the cutover chose, stored in the cutover record.
type cutOptions struct {
	Verification      string            `json:"verification"`
	TableVerification map[string]string `json:"tableVerification,omitempty"`
	Owner             string            `json:"owner"`
	SequenceMargin    *int64            `json:"sequenceMargin,omitempty"`
	Acknowledge       []string          `json:"acknowledge,omitempty"`
}

func optionsOf(in TaskInput) cutOptions {
	o := cutOptions{Verification: "keys"}
	if v, ok := in.Request["verification"].(string); ok && v != "" {
		o.Verification = v
	}
	if tv, ok := in.Request["tableVerification"].(map[string]any); ok {
		o.TableVerification = map[string]string{}
		for k, v := range tv {
			if s, ok := v.(string); ok {
				o.TableVerification[k] = s
			}
		}
	}
	o.Owner, _ = in.Request["owner"].(string)
	switch v := in.Request["sequenceMargin"].(type) {
	case float64:
		n := int64(v)
		o.SequenceMargin = &n
	case int64:
		o.SequenceMargin = &v
	}
	for a := range ackList(in.Request["acknowledge"]) {
		o.Acknowledge = append(o.Acknowledge, a)
	}
	sort.Strings(o.Acknowledge)
	return o
}

func (o cutOptions) levelOf(table string) cdcmap.VerifyLevel {
	if l, ok := o.TableVerification[table]; ok {
		return cdcmap.VerifyLevel(l)
	}
	return cdcmap.VerifyLevel(o.Verification)
}

func (o cutOptions) acks() map[string]bool {
	out := map[string]bool{}
	for _, a := range o.Acknowledge {
		out[a] = true
	}
	return out
}

func loadOptions(c cdcstore.Cutover) (cutOptions, error) {
	var o cutOptions
	if len(c.Options) == 0 {
		return o, problem.New(problem.CutoverNotReady, "The cutover record has no request.")
	}
	return o, json.Unmarshal(c.Options, &o)
}

// ---- the readiness check ---------------------------------------------------------------------------------------------------------------------------------------------------

type progressRow struct {
	Pos     cce.Position
	Epoch   int64
	Seq     int64
	Updated time.Time
}

func readProgress(ctx context.Context, tc *pgx.Conn, id int64) (progressRow, error) {
	var txt string
	var r progressRow
	if err := tc.QueryRow(ctx, `SELECT position::text, restore_epoch, commit_seq, updated_at FROM kingres_mirror.progress WHERE mirror_id = $1`, id).Scan(&txt, &r.Epoch, &r.Seq, &r.Updated); err != nil {
		return r, fmt.Errorf("the progress row: %w", err)
	}
	p, err := cdcnative.DecodePosition(txt)
	r.Pos = p
	return r, err
}

func durabilityOf(setting string) cdccutover.Durability {
	switch setting {
	case "on":
		return cdccutover.DurSync
	case "remote_apply":
		return cdccutover.DurSyncApply
	}
	return cdccutover.DurAsync
}

// facts reads what the readiness check needs, at the moment of the request.
func (d *Driver) facts(ctx context.Context, m cdcstore.Mirror, recs []cdcstore.TableRecord, owner string) (cdccutover.Facts, error) {
	f := cdccutover.Facts{State: cdccutover.State(m.State), EveryServerHasPackage: true}
	for _, r := range recs {
		st := cdccutover.TableState(r.State)
		if st == cdccutover.TableReleased {
			continue
		}
		f.Tables = append(f.Tables, cdccutover.TableFacts{Name: srcName(r), State: st, SkippedEvents: r.SkippedEvents})
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return f, fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	pr, err := readProgress(ctx, tc, m.ID)
	if err != nil {
		return f, err
	}
	f.RestoreEpochMatches = pr.Epoch == m.RestoreEpoch
	f.RecordPositionMatches = pr.Seq >= m.RecordSeq
	var sc string
	if err := tc.QueryRow(ctx, `SHOW synchronous_commit`).Scan(&sc); err != nil {
		return f, err
	}
	f.Durability = durabilityOf(sc)
	var n int
	if err := tc.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname = $1`, owner).Scan(&n); err != nil {
		return f, err
	}
	f.OwnerRoleExists = owner != "" && n == 1 && !d.ownerRefused(owner)
	return f, nil
}

// ---- cdc.cutover ---------------------------------------------------------------------------------------------------------------------------------------------------------

// cutoverBegin checks the request against the stored plan and the readiness of the mirror, records the confirmation and moves the mirror to cutover. A mirror that is in cutover
// already (a request asked again after a lag, a straggler or a failed verification) goes on from the stored request when the plan digest is the same.
func (d *Driver) cutoverBegin(ctx context.Context, in TaskInput) error {
	m, _, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if err := cutProblemOf(cdccutover.Allowed(cdccutover.State(m.State), cdccutover.ReqCutover)); err != nil {
		return err
	}
	cut, err := d.Cut.OpenCutover(ctx, m.ID)
	if err != nil {
		return problem.New(problem.CutoverNotReady, "There is no plan: run the plan of the cutover first.")
	}
	var plan cdccutover.Plan
	if err := json.Unmarshal(cut.Plan, &plan); err != nil {
		return err
	}
	opts := optionsOf(in)
	req := cdccutover.CutoverRequest{Confirm: cdccutover.ConfirmText, PlanDigest: fmt.Sprint(in.Request["planDigest"]), Acks: opts.acks()}
	if err := cutProblemOf(cdccutover.CheckRequest(plan, req)); err != nil {
		return err
	}
	for _, t := range plan.Tables {
		lv := opts.levelOf(t.Name)
		if !lv.Valid() {
			return problem.Validation("The request is not valid.", problem.FieldError{Field: "/verification", Message: "must be counts, keys or checksums", Code: "unknown_value"})
		}
		if lv == cdcmap.LevelCounts && !opts.hasAck(cdccutover.AckVerificationCountsOnly) {
			return problem.Validation("The request is not valid.", problem.FieldError{Field: "/acknowledge", Message: "the level counts needs " + cdccutover.AckVerificationCountsOnly, Code: "ack_required"})
		}
	}
	if m.State == string(cdccutover.Cutover) {
		tc, err := d.Target(ctx, m.Database)
		if err != nil {
			return fmt.Errorf("the target: %w", err)
		}
		defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
		// asked again: the stored request is kept and the steps are idempotent; a request that differs from the stored one (a stronger level after a failed comparison)
		// is refused instead of being dropped without a word (review of phase 25 M6)
		if cut, cerr := d.Cut.OpenCutover(ctx, m.ID); cerr == nil {
			if stored, lerr := loadOptions(cut); lerr == nil && !sameOptions(stored, opts) {
				return cutProblem(&cdccutover.Error{Code: cdccutover.CodeCutoverOpen, Detail: "a cutover is open with other options: cancel it, then ask again with the new ones"})
			}
		}
		return d.dropForeignKeys(ctx, m, tc)
	}
	if !plan.DefaultsPlanned {
		return problem.New(problem.CutoverNotReady, "This plan was made by an older release and says nothing about the column defaults of the source: make a new plan.")
	}
	if !plan.GeneratedPlanned {
		return problem.New(problem.CutoverNotReady, "This plan was made by an older release and says nothing about the generated columns of the source: make a new plan.")
	}
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	f, err := d.facts(ctx, m, recs, opts.Owner)
	if err != nil {
		return err
	}
	if err := cutProblemOf(cdccutover.CheckReady(f)); err != nil {
		return err
	}
	ob, _ := json.Marshal(opts)
	if err := d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{Phase: "level", Options: ob, Confirmed: true, ConfirmedBy: opts.Owner, ClearCode: true}); err != nil {
		return cutStoreErr(err)
	}
	if _, err := cdccutover.Next(cdccutover.Streaming, cdccutover.EvCutover); err != nil {
		return cutProblem(err)
	}
	if _, err := d.Run.SystemTransition(ctx, m.ID, cdcmirror.Cutover, "cutover", opts.Owner); err != nil {
		return cutStoreErr(err)
	}
	return d.audit("cutoverCdcMirror", map[string]any{"mirrorId": m.ID, "verification": opts.Verification})
}

// hasAck says whether the options name the acknowledgement.
func (o cutOptions) hasAck(code string) bool { return o.acks()[code] }

func (d *Driver) inCutover(ctx context.Context, in TaskInput) (cdcstore.Mirror, cdcstore.Source, cdcstore.Cutover, cutOptions, error) {
	m, s, err := d.cutMirror(ctx, in)
	if err != nil {
		return m, s, cdcstore.Cutover{}, cutOptions{}, err
	}
	if m.State != string(cdccutover.Cutover) {
		return m, s, cdcstore.Cutover{}, cutOptions{}, problem.New(problem.CutoverNotReady, "The mirror is "+m.State+", not in a cutover.")
	}
	cut, err := d.Cut.OpenCutover(ctx, m.ID)
	if err != nil {
		return m, s, cut, cutOptions{}, problem.New(problem.CutoverNotReady, "There is no open cutover record.")
	}
	opts, err := loadOptions(cut)
	return m, s, cut, opts, err
}

// failCut records the code of a failed step in the cutover record and returns the error.
func (d *Driver) failCut(ctx context.Context, id int64, err error) error {
	var p *problem.Problem
	code := "failed"
	if errors.As(err, &p) {
		code = string(p.Code)
	}
	_ = d.Cut.UpdateCutover(context.WithoutCancel(ctx), id, cdcstore.CutoverUpdate{LastCode: code})
	return err
}

// proof is the result of the proof of the level.
type proof struct {
	P         cce.Position
	ReachedAt time.Time
	Committed cce.Position
}

// proveLevel is the level of the cutover (design section 6 (b)): the point P is written once, the proof waits until the committed position passes it, then until the quiet window
// has passed with the stream alive and no transaction of a selected table above P. A transaction above P at any time is a writer that was not stopped.
func (d *Driver) proveLevel(ctx context.Context, m cdcstore.Mirror, src CutoverSource) (proof, error) {
	var out proof
	if d.Stream == nil {
		return out, problem.New(problem.RunnerUnavailable, "The stream of the mirror cannot be observed by this server.")
	}
	set := d.settings(ctx)
	quiet := time.Duration(set.Int("cutover.quietSeconds")) * time.Second
	window := cdccutover.QuietWindow(src.Kind(), quiet, CaptureInterval(src.Kind()), 0)
	if q, ok := src.(QuietWindowSource); ok && q.ByQuietWindow() {
		window = cdccutover.FallbackWindow(src.Kind(), quiet, CaptureInterval(src.Kind()), 0)
	}
	wait := time.Duration(set.Int("cutoverWaitMinutes")) * time.Minute
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return out, fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	nonce := fmt.Sprintf("%d-%d", m.ID, time.Now().UnixNano())
	p, err := src.Level(ctx, m.ID, nonce)
	if err != nil {
		return out, err
	}
	out.P = p
	pf := cdccutover.NewProof(nonce, window)
	deadline := time.Now().Add(wait)
	tick := time.NewTicker(LevelPoll)
	defer tick.Stop()
	reached := false
	for {
		now := time.Now()
		v := d.Stream(m.ID).View()
		if v.DataAbove(p.Order) {
			pf.Txn("", v.LastData, true, true)
		}
		if !reached {
			pr, err := readProgress(ctx, tc, m.ID)
			if err != nil {
				return out, err
			}
			covered := pr.Pos.Kind == p.Kind && bytes.Compare(pr.Pos.Order, p.Order) >= 0
			if covered && p.GTID != "" && (p.Kind == cce.KindMySQL || p.Kind == cce.KindMariaDB) {
				// the target must hold the head's executed set, not only the order of the last item handed over (review H1)
				ok, gerr := cce.GTIDContains(p.Kind, pr.Pos.GTID, p.GTID)
				covered = gerr == nil && ok
			}
			if covered {
				reached, out.ReachedAt, out.Committed = true, now, pr.Pos
				pf.Reached(nonce, now, false)
			}
		}
		if reached && !v.LastBeat.IsZero() {
			pf.Alive(v.LastBeat)
		}
		st, w := pf.Check(now, AliveGrace)
		switch st {
		case cdccutover.Proven:
			return out, nil
		case cdccutover.Writers:
			return out, cutProblem(st.Error(w))
		}
		if now.After(deadline) {
			why := "the stream did not reach the point of the level (is the mirror running?)"
			if reached {
				why = "the stream was not alive for the whole quiet window"
			}
			return out, problem.New(problem.CutoverNotLevel, "level_late: "+why+".")
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return out, ctx.Err()
		}
	}
}

func posJSON(p cce.Position) json.RawMessage { return json.RawMessage(cdcnative.EncodePosition(p)) }

// cutoverLevel proves the level and records the point and the answer.
func (d *Driver) cutoverLevel(ctx context.Context, in TaskInput) error {
	m, s, _, _, err := d.inCutover(ctx, in)
	if err != nil {
		return err
	}
	src, err := d.openCutSource(ctx, m, s)
	if err != nil {
		return err
	}
	defer src.Close()
	if w, err := src.Writers(ctx); err == nil && len(w) > 0 {
		_ = d.Run.AppendEvent(ctx, m.ID, "cutover_open_writers", "", map[string]any{"sessions": w})
	}
	pr, err := d.proveLevel(ctx, m, src)
	if err != nil {
		return d.failCut(ctx, m.ID, err)
	}
	_ = d.Run.AppendEvent(ctx, m.ID, "cutover_level_proven", "", map[string]any{"levelTarget": string(posJSON(pr.P)), "committed": string(posJSON(pr.Committed))})
	now := time.Now()
	if err := d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{Phase: "verify", LevelTarget: posJSON(pr.P), LevelReached: posJSON(pr.Committed), ProofAt: &now, ClearCode: true}); err != nil {
		return cutStoreErr(err)
	}
	return d.audit("cdc.cutoverLevel", map[string]any{"mirrorId": m.ID})
}

// verifyResult is the row of the report of the verification: never a value.
type verifyResult struct {
	Table  string `json:"table"`
	Level  string `json:"level"`
	Source string `json:"source"`
	Target string `json:"target"`
	Result string `json:"result"`
}

// cutoverVerify compares every mirrored table on the two sides at its level.
func (d *Driver) cutoverVerify(ctx context.Context, in TaskInput) error {
	m, s, cut, opts, err := d.inCutover(ctx, in)
	if err != nil {
		return err
	}
	src, err := d.openCutSource(ctx, m, s)
	if err != nil {
		return err
	}
	defer src.Close()
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	cat, err := src.Catalog(ctx, recs)
	if err != nil {
		return err
	}
	var plan cdccutover.Plan
	if err := json.Unmarshal(cut.Plan, &plan); err != nil {
		return err
	}
	// a column that does not come and that the confirmed plan does not name (made at the source after the plan, or a cutover that an older release began)
	if g, ok := unnamedGenerated(plan, cat); ok {
		return d.failCut(ctx, m.ID, problem.New(problem.CutoverNotReady, "The values of the generated column "+g.Table+"."+g.Column+" are not carried and the plan does not say so: cancel the cutover and make a new plan."))
	}
	if err := d.missingOnTarget(ctx, m, recs, cat); err != nil {
		return d.failCut(ctx, m.ID, err)
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	var results []verifyResult
	var bad []string
	var notCompared []string
	for _, r := range recs {
		name := srcName(r)
		if r.State == "excluded" {
			notCompared = append(notCompared, name)
			continue
		}
		if r.State == "released" {
			continue
		}
		sh := cat.Shapes[name]
		lv := opts.levelOf(name)
		if q, ok := src.(QuietWindowSource); ok {
			lv = cdccutover.RaiseVerification(lv, q.ByQuietWindow())
		}
		sd, err := src.Digest(ctx, r, sh, lv)
		if err != nil {
			return d.failCut(ctx, m.ID, problem.New(problem.VerificationFailed, "The source side of "+name+" could not be read: "+clipText(err.Error())))
		}
		var td cdcmap.TableDigest
		if tdg, ok := src.(TargetDigester); ok {
			td, err = tdg.TargetDigest(ctx, tc, r, sh, lv)
		} else {
			td, err = RunDigest(ctx, tc, pgx.RepeatableRead, r.TargetSchema, r.TargetTable, digestColumns(lv, sh), "")
		}
		if err != nil {
			return d.failCut(ctx, m.ID, problem.New(problem.VerificationFailed, "The target side of "+name+" could not be read: "+clipText(err.Error())))
		}
		diff, err := cdcmap.Compare(lv, sd, td)
		if err != nil {
			return err
		}
		res := "ok"
		if diff != cdcmap.DiffNone {
			res = string(diff)
			bad = append(bad, name+" ("+res+": source "+strconv.FormatUint(sd.Rows, 10)+" rows, target "+strconv.FormatUint(td.Rows, 10)+")")
		}
		results = append(results, verifyResult{Table: name, Level: string(lv), Source: sd.String(), Target: td.String(), Result: res})
	}
	if ss, ok := src.(SnapshotSource); ok && ss.ReadNotOneSnapshot() {
		// the reads of the source were not one snapshot (SQL Server without snapshot isolation, Db2): the verification counts only with a quiet window that held across it (review M10)
		if err := d.provenQuiet(ctx, m, cut, src); err != nil {
			return d.failCut(ctx, m.ID, err)
		}
	}
	rep, _ := json.Marshal(map[string]any{"tables": results, "notCompared": notCompared, "at": time.Now().UTC().Format(time.RFC3339)})
	up := cdcstore.CutoverUpdate{Verification: rep}
	if len(bad) == 0 {
		up.Phase = "sequences"
	}
	if err := d.Cut.UpdateCutover(ctx, m.ID, up); err != nil {
		return cutStoreErr(err)
	}
	if len(bad) > 0 {
		d.verifyDetail(ctx, m, cut, tc, results)
		return d.failCut(ctx, m.ID, problem.New(problem.VerificationFailed, "The tables differ: "+strings.Join(bad, ", ")+". Ask again after a lag, or cancel the cutover and copy the table again."))
	}
	_ = d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{ClearCode: true})
	return d.audit("cdc.cutoverVerified", map[string]any{"mirrorId": m.ID, "tables": len(results)})
}

// verifyDetail records where the stream and the target stood when a verification found a difference (counts and positions, never a value): the point of the level, the
// committed position of the target now, the order of the last transaction of a selected table that the stream delivered, and the results of the verification.
func (d *Driver) verifyDetail(ctx context.Context, m cdcstore.Mirror, cut cdcstore.Cutover, tc *pgx.Conn, results []verifyResult) {
	det := map[string]any{"levelTarget": string(cut.LevelTarget), "tables": results}
	if pr, err := readProgress(context.WithoutCancel(ctx), tc, m.ID); err == nil {
		det["committed"] = cdcnative.EncodePosition(pr.Pos)
	}
	if d.Stream != nil {
		v := d.Stream(m.ID).View()
		det["streamDataOrder"] = fmt.Sprintf("%x", v.DataOrder)
	}
	_ = d.Run.AppendEvent(context.WithoutCancel(ctx), m.ID, "verification_difference", "", det)
}

// provenQuiet is the proof that a verification which was not one snapshot of the source needs (review M10): the stream was watched by this process since the proof of the level,
// no transaction of a selected table arrived above the point of the level, and the quiet window of the kind then passes with the stream alive after the last read. The result
// of a read that raced a commit is a difference the administrator cannot tell from a lost row, so without the proof the answer is "not proven", never "equal".
func (d *Driver) provenQuiet(ctx context.Context, m cdcstore.Mirror, cut cdcstore.Cutover, src CutoverSource) error {
	how := "enable snapshot isolation on the source database (SQL Server: ALLOW_SNAPSHOT_ISOLATION ON) or stop every writer of the selected tables (Db2), then ask again"
	notProven := func(why string) error {
		return problem.New(problem.VerificationFailed, "not proven: the source reads of the verification were not one snapshot, and "+why+"; "+how+".")
	}
	if d.Stream == nil || cut.ProofAt == nil || len(cut.LevelTarget) == 0 {
		return notProven("the stream of the mirror cannot be observed")
	}
	p, err := cdcnative.DecodePosition(string(cut.LevelTarget))
	if err != nil {
		return err
	}
	set := d.settings(ctx)
	quiet := time.Duration(set.Int("cutover.quietSeconds")) * time.Second
	window := cdccutover.FallbackWindow(src.Kind(), quiet, CaptureInterval(src.Kind()), 0)
	act := d.Stream(m.ID)
	if act.View().Started.After(*cut.ProofAt) {
		return notProven("this server did not watch the stream since the proof of the level")
	}
	end := time.Now().Add(window)
	tick := time.NewTicker(LevelPoll)
	defer tick.Stop()
	for {
		now := time.Now()
		v := act.View()
		if v.DataAbove(p.Order) {
			return notProven("a transaction of a selected table arrived after the level (a writer that was not stopped)")
		}
		if v.LastBeat.IsZero() || now.Sub(v.LastBeat) > AliveGrace {
			return notProven("the stream of the mirror was not alive")
		}
		if !now.Before(end) {
			return nil
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// cutoverSequences makes the owning columns identity columns and sets the sequence on every server to greatest(source, max(column)) + margin.
func (d *Driver) cutoverSequences(ctx context.Context, in TaskInput) error {
	m, s, cut, opts, err := d.inCutover(ctx, in)
	if err != nil {
		return err
	}
	src, err := d.openCutSource(ctx, m, s)
	if err != nil {
		return err
	}
	defer src.Close()
	pl, err := d.makePlan(ctx, m, src, opts.Owner)
	if err != nil {
		return err
	}
	for _, a := range pl.Plan.RequiredAcks() {
		if !opts.acks()[a] {
			return d.failCut(ctx, m.ID, problem.New(problem.CutoverNotReady, "plan_changed: the source now needs the acknowledgement "+a+"; plan again."))
		}
	}
	margin := d.settings(ctx).Int("cutover.sequenceMargin")
	if opts.SequenceMargin != nil {
		margin = *opts.SequenceMargin
	}
	var todo []seqDecision
	for _, sd := range pl.Seqs {
		if sd.Disp == cdccutover.DispSet {
			todo = append(todo, sd)
		}
	}
	// the defaults of the confirmed plan: the verification is done, and no replicated row is inserted without its values from here on
	if err := d.cutoverDefaults(ctx, m, cut, pl); err != nil {
		return err
	}
	if len(todo) == 0 {
		return d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{Phase: "foreign_keys"})
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	servers, err := d.Nodes.Servers(ctx, m.Database)
	if err != nil {
		return err
	}
	for _, sd := range todo {
		rec := pl.ByName[sd.Seq.Table]
		tq, err := sqlx.QualifiedIdent(rec.TargetSchema, rec.TargetTable)
		if err != nil {
			return err
		}
		cq, err := sqlx.NewIdent(sd.Seq.Column)
		if err != nil {
			return err
		}
		obj := rec.TargetSchema + "." + rec.TargetTable + "|" + sd.Seq.Column
		var ident string
		if err := tc.QueryRow(ctx, `SELECT a.attidentity::text FROM pg_catalog.pg_attribute a WHERE a.attrelid = $1::pg_catalog.text::pg_catalog.regclass AND a.attname = $2`, tq.String(), sd.Seq.Column).Scan(&ident); err != nil {
			return fmt.Errorf("the column %s of %s: %w", sd.Seq.Column, rec.TargetTable, err)
		}
		if ident == "" {
			if err := d.Cut.PutObject(ctx, m.ID, "target", "identity", obj, "planned"); err != nil {
				return err
			}
			if _, err := tc.Exec(ctx, "ALTER TABLE "+tq.String()+" ALTER COLUMN "+cq.String()+" ADD GENERATED BY DEFAULT AS IDENTITY"); err != nil {
				return d.failCut(ctx, m.ID, problem.New(problem.Conflict, "The identity of "+obj+" could not be made: "+clipText(err.Error())))
			}
			if err := d.Cut.PutObject(ctx, m.ID, "target", "identity", obj, "created"); err != nil {
				return err
			}
		}
		var max *int64
		if err := tc.QueryRow(ctx, "SELECT pg_catalog.max("+cq.String()+")::pg_catalog.int8 FROM "+tq.String()).Scan(&max); err != nil {
			return fmt.Errorf("the largest value of %s: %w", obj, err)
		}
		v, err := cdccutover.SequenceValue(sd.Seq.LastUsed(), max, margin, sd.Seq.ColType)
		if err != nil {
			return d.failCut(ctx, m.ID, cutProblem(err))
		}
		lit, _ := sqlx.QuoteLiteral(tq.String())
		cl, _ := sqlx.QuoteLiteral(sd.Seq.Column)
		stmt := fmt.Sprintf(`SELECT pg_catalog.setval(s.seq, GREATEST(%[1]d, coalesce(pg_catalog.pg_sequence_last_value(s.seq), 0)), true) FROM (SELECT pg_catalog.pg_get_serial_sequence(%[2]s, %[3]s)::pg_catalog.regclass AS seq WHERE pg_catalog.to_regclass(%[2]s) IS NOT NULL) s WHERE s.seq IS NOT NULL`, v, lit, cl)
		for _, srv := range servers {
			if err := d.Nodes.Exec(ctx, m.Database, srv, []string{stmt}); err != nil {
				return fmt.Errorf("setting the sequence of %s on %s: %w", obj, srv, err)
			}
		}
	}
	return d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{Phase: "foreign_keys"})
}

// cutoverForeignKeys makes the foreign keys that the plan said are made: NOT VALID first, then validated one at a time.
func (d *Driver) cutoverForeignKeys(ctx context.Context, in TaskInput) error {
	m, s, _, opts, err := d.inCutover(ctx, in)
	if err != nil {
		return err
	}
	src, err := d.openCutSource(ctx, m, s)
	if err != nil {
		return err
	}
	defer src.Close()
	pl, err := d.makePlan(ctx, m, src, opts.Owner)
	if err != nil {
		return err
	}
	for _, a := range pl.Plan.RequiredAcks() {
		if !opts.acks()[a] {
			return d.failCut(ctx, m.ID, problem.New(problem.CutoverNotReady, "plan_changed: the source now needs the acknowledgement "+a+"; plan again."))
		}
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	for _, dec := range pl.FKs {
		if dec.Disposition != cdccutover.FKCreate {
			continue
		}
		t, rt := pl.ByName[dec.FK.Table], pl.ByName[dec.FK.RefTable]
		tq, err := sqlx.QualifiedIdent(t.TargetSchema, t.TargetTable)
		if err != nil {
			return err
		}
		rq, err := sqlx.QualifiedIdent(rt.TargetSchema, rt.TargetTable)
		if err != nil {
			return err
		}
		con, err := sqlx.NewIdent(dec.FK.Name)
		if err != nil {
			return err
		}
		cols, refs := identList(dec.FK.Columns), identList(dec.FK.RefColumns)
		obj := t.TargetSchema + "." + t.TargetTable + "|" + dec.FK.Name
		var have bool
		if err := tc.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_constraint WHERE conname = $1 AND conrelid = $2::pg_catalog.text::pg_catalog.regclass)`, dec.FK.Name, tq.String()).Scan(&have); err != nil {
			return err
		}
		if !have {
			if err := d.Cut.PutObject(ctx, m.ID, "target", "foreign_key", obj, "planned"); err != nil {
				return err
			}
			stmt := fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s) ON DELETE %s ON UPDATE %s NOT VALID", tq, con, cols, rq, refs, dec.OnDelete, dec.OnUpdate)
			if _, err := tc.Exec(ctx, stmt); err != nil {
				return d.failCut(ctx, m.ID, problem.New(problem.FkUnresolved, "The foreign key "+dec.FK.Name+" of "+srcName(t)+" could not be made on the target: "+clipText(err.Error())))
			}
			if err := d.Cut.PutObject(ctx, m.ID, "target", "foreign_key", obj, "created"); err != nil {
				return err
			}
		}
		if dec.Validate {
			if _, err := tc.Exec(ctx, "ALTER TABLE "+tq.String()+" VALIDATE CONSTRAINT "+con.String()); err != nil {
				return d.failCut(ctx, m.ID, problem.New(problem.FkUnresolved, "The foreign key "+dec.FK.Name+" of "+srcName(t)+" is violated by the rows of the target: "+clipText(err.Error())))
			}
		}
	}
	return d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{Phase: "ready", ClearCode: true})
}

func identList(cols []string) string {
	out := make([]string, len(cols))
	for i, c := range cols {
		id, err := sqlx.NewIdent(c)
		if err != nil {
			out[i] = pgx.Identifier{c}.Sanitize()
			continue
		}
		out[i] = id.String()
	}
	return strings.Join(out, ", ")
}

// ---- cdc.cutover.cancel --------------------------------------------------------------------------------------------------------------------------------------------------

// cutoverCancel removes what the cutover made on the target (the foreign keys and the identity columns; the values that setval set stay), sets the mirror back to streaming and
// closes the cutover record. It is refused once the point of no return was recorded (the mirror is finishing).
func (d *Driver) cutoverCancel(ctx context.Context, in TaskInput) error {
	m, _, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == string(cdccutover.Streaming) {
		return nil // an earlier run of this task ended it
	}
	if _, err := cdccutover.Next(cdccutover.State(m.State), cdccutover.EvCancel); err != nil {
		return cutProblem(err)
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	if err := d.dropForeignKeys(ctx, m, tc); err != nil {
		return err
	}
	if err := d.dropDefaults(ctx, m, tc); err != nil {
		return err
	}
	ids, err := d.Cut.ListObjects(ctx, m.ID, "identity")
	if err != nil {
		return err
	}
	for _, o := range ids {
		tbl, col, ok := strings.Cut(o.Name, "|")
		if !ok || o.Side != "target" {
			continue
		}
		q, err := sqlx.QualifiedIdent(strings.SplitN(tbl, ".", 2)[0], strings.SplitN(tbl, ".", 2)[1])
		if err != nil {
			return err
		}
		id, err := sqlx.NewIdent(col)
		if err != nil {
			return err
		}
		if _, err := tc.Exec(ctx, "ALTER TABLE "+q.String()+" ALTER COLUMN "+id.String()+" DROP IDENTITY IF EXISTS"); err != nil {
			return fmt.Errorf("removing the identity %s: %w", o.Name, err)
		}
		if err := d.Cut.PutObject(ctx, m.ID, "target", "identity", o.Name, "dropped"); err != nil {
			return err
		}
	}
	if _, err := d.Run.SystemTransition(ctx, m.ID, cdcmirror.Streaming, "cutover_cancelled", ""); err != nil {
		return cutStoreErr(err)
	}
	if err := d.Cut.CutoverEnds(ctx, m.ID, "cancelled", ""); err != nil {
		return err
	}
	return d.audit("cancelCdcCutover", map[string]any{"mirrorId": m.ID})
}

// ---- cdc.finish ----------------------------------------------------------------------------------------------------------------------------------------------------------

// finishProve is step 1 of the finish: the level is proved again unless the proof of the cutover is recent and the stream has shown no transaction above its point since (in
// this process: a new leader has no such memory and proves again). A mirror that is finishing already has passed this step.
func (d *Driver) finishProve(ctx context.Context, in TaskInput) error {
	m, s, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == string(cdccutover.Finishing) || m.State == string(cdccutover.Finished) {
		return nil
	}
	if m.State != string(cdccutover.Cutover) {
		return problem.New(problem.CutoverNotReady, "The mirror is "+m.State+", not in a cutover.")
	}
	cut, err := d.Cut.OpenCutover(ctx, m.ID)
	if err != nil || cut.Phase != "ready" {
		return problem.New(problem.CutoverNotReady, "The cutover is not ready: its steps have not all ended.")
	}
	if in.Owner == "" {
		return problem.New(problem.OwnerRoleInvalid, "The new owner is not known.")
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	var n int
	err = tc.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_roles WHERE rolname = $1`, in.Owner).Scan(&n)
	_ = tc.Close(context.WithoutCancel(ctx))
	if err != nil {
		return err
	}
	if n != 1 || d.ownerRefused(in.Owner) {
		return problem.New(problem.OwnerRoleInvalid, "The role "+in.Owner+" cannot own the tables: it does not exist, or it is a role of the cluster.")
	}
	if err := d.finishGenerated(ctx, m, s, cut); err != nil {
		return err
	}
	var p cce.Position
	if len(cut.LevelTarget) > 0 {
		if p, err = cdcnative.DecodePosition(string(cut.LevelTarget)); err != nil {
			return err
		}
	}
	readyMax := time.Duration(d.settings(ctx).Int("cutover.readyMaxMinutes")) * time.Minute
	fresh := cut.ProofAt == nil || cdccutover.ReProofNeeded(*cut.ProofAt, time.Now(), readyMax)
	if d.Stream != nil && !fresh {
		v := d.Stream(m.ID).View()
		if v.Started.After(*cut.ProofAt) {
			fresh = true // this process did not watch the stream since the proof
		} else if v.DataAbove(p.Order) {
			return d.failCut(ctx, m.ID, problem.New(problem.CutoverNotLevel, "writers_active: a transaction of a selected table arrived after the level; nothing was removed."))
		}
	}
	if !fresh {
		return nil
	}
	src, err := d.openCutSource(ctx, m, s)
	if err != nil {
		return err
	}
	defer src.Close()
	pr, err := d.proveLevel(ctx, m, src)
	if err != nil {
		return d.failCut(ctx, m.ID, err)
	}
	now := time.Now()
	return d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{LevelTarget: posJSON(pr.P), LevelReached: posJSON(pr.Committed), ProofAt: &now, ClearCode: true})
}

// unnamedGenerated is a column of the catalog whose values are not carried and that the plan does not name.
func unnamedGenerated(plan cdccutover.Plan, cat SourceCatalog) (cdccutover.PlanGenerated, bool) {
	for _, g := range cat.Generated {
		if !slices.ContainsFunc(plan.GeneratedNotCarried, func(p cdccutover.PlanGenerated) bool { return p.Table == g.Table && p.Column == g.Column }) {
			return g, true
		}
	}
	return cdccutover.PlanGenerated{}, false
}

// finishGenerated holds the finish of a cutover when nothing may be removed yet: the source has a generated column whose values are missing and that the confirmed plan does
// not name (a plan of an older release, or a column made after the plan), or one that the target does not have.
func (d *Driver) finishGenerated(ctx context.Context, m cdcstore.Mirror, s cdcstore.Source, cut cdcstore.Cutover) error {
	var plan cdccutover.Plan
	if len(cut.Plan) > 0 {
		if err := json.Unmarshal(cut.Plan, &plan); err != nil {
			return err
		}
	}
	src, err := d.openCutSource(ctx, m, s)
	if err != nil {
		return err
	}
	defer src.Close()
	recs, err := d.Run.ListTables(ctx, m.ID)
	if err != nil {
		return err
	}
	cat, err := src.Catalog(ctx, recs)
	if err != nil {
		return err
	}
	if g, ok := unnamedGenerated(plan, cat); ok {
		return d.failCut(ctx, m.ID, problem.New(problem.CutoverNotReady, "The values of the generated column "+g.Table+"."+g.Column+" are not carried and the plan of this cutover does not say so: nothing was removed. Cancel the cutover and make a new plan."))
	}
	if err := d.missingOnTarget(ctx, m, recs, cat); err != nil {
		return d.failCut(ctx, m.ID, err)
	}
	return nil
}

// missingOnTarget refuses a column whose values are not carried and that the target table does not have at all: it was made at the source after the mirror began, and
// a generated column does not change the structure that the reader watches, so nothing else would notice that the column is lost.
func (d *Driver) missingOnTarget(ctx context.Context, m cdcstore.Mirror, recs []cdcstore.TableRecord, cat SourceCatalog) error {
	if len(cat.Generated) == 0 {
		return nil
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	for _, g := range cat.Generated {
		i := slices.IndexFunc(recs, func(r cdcstore.TableRecord) bool { return srcName(r) == g.Table })
		if i < 0 {
			continue
		}
		q, err := sqlx.QualifiedIdent(recs[i].TargetSchema, recs[i].TargetTable)
		if err != nil {
			return err
		}
		var there bool
		if err := tc.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid = pg_catalog.to_regclass($1) AND attname = $2 AND NOT attisdropped)`, q.String(), g.Column).Scan(&there); err != nil {
			return fmt.Errorf("the columns of the target: %w", err)
		}
		if !there {
			return problem.New(problem.CutoverNotReady, "The target table "+recs[i].TargetSchema+"."+recs[i].TargetTable+" has no column "+g.Column+": the generated column was made at the source after the mirror began, "+
				"and the column and its values would be lost. Cancel the cutover, stop the mirror and start a new one.")
		}
	}
	return nil
}

// finishCommit records the point of no return: the state becomes finishing. The runner stops because the state is no longer one it runs in; the next step waits for the end of its
// connection to the slot before the slot is dropped.
func (d *Driver) finishCommit(ctx context.Context, in TaskInput) error {
	m, _, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == string(cdccutover.Finishing) || m.State == string(cdccutover.Finished) {
		return nil
	}
	// the last look before the point of no return (review of phase 24, M5): nothing of a selected table may have arrived above the point of the level since the proof
	// The view lives in the memory of this process: one that began after the proof (a restart, or the task moved to another leader) saw nothing of the time between, so it
	// cannot vouch for it (review of 0.5.0, M1). The step then fails and the next run of the finish proves the level again, as finishProve does.
	if cut, err := d.Cut.OpenCutover(ctx, m.ID); err == nil && d.Stream != nil && len(cut.LevelTarget) > 0 {
		v := d.Stream(m.ID).View()
		if cut.ProofAt == nil || v.Started.After(*cut.ProofAt) {
			return d.failCut(ctx, m.ID, problem.New(problem.CutoverNotLevel, "writers_active: this server did not watch the stream since the proof of the level, so it cannot tell whether a writer wrote after it; nothing was removed. Run the finish again to prove the level again."))
		}
		if p, err := cdcnative.DecodePosition(string(cut.LevelTarget)); err == nil && v.DataAbove(p.Order) {
			return d.failCut(ctx, m.ID, problem.New(problem.CutoverNotLevel, "writers_active: a transaction of a selected table arrived after the proof; nothing was removed."))
		}
	}
	if err := d.Cut.UpdateCutover(ctx, m.ID, cdcstore.CutoverUpdate{Phase: "finishing"}); err != nil {
		return cutStoreErr(err)
	}
	if _, err := cdccutover.Next(cdccutover.Cutover, cdccutover.EvCommitted); err != nil {
		return cutProblem(err)
	}
	if _, err := d.Run.SystemTransition(ctx, m.ID, cdcmirror.Finishing, "committed", in.Owner); err != nil {
		return cutStoreErr(err)
	}
	return d.audit("finishCdcMirror", map[string]any{"mirrorId": m.ID, "owner": in.Owner})
}

// finishSource drops the slot and the publication the product made (nothing else is ever removed from the source).
func (d *Driver) finishSource(ctx context.Context, in TaskInput) error {
	m, s, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if s.Kind != "postgres" {
		return nil // nothing on a Debezium source belongs to the product
	}
	if m.State == string(cdccutover.Finished) {
		return nil
	}
	return d.stopSourceIn(ctx, m)
}

// finishTables removes the guard, gives every table to the owner, drops the progress row and the roles.
func (d *Driver) finishTables(ctx context.Context, in TaskInput) error {
	m, _, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == string(cdccutover.Finished) {
		return nil
	}
	in.Request = map[string]any{"tables": "keep"}
	return d.stopTablesIn(ctx, m, in)
}

// finishEnd marks the tables released, leaves the objects with the tables, ends the cutover record and moves the mirror to finished. The journal keeps the statements for the
// administrator of the source (printed, never run).
func (d *Driver) finishEnd(ctx context.Context, in TaskInput) error {
	m, s, err := d.cutMirror(ctx, in)
	if err != nil {
		return err
	}
	if m.State == string(cdccutover.Finished) {
		return nil
	}
	if err := d.Cut.SetTablesReleased(ctx, m.ID); err != nil {
		return err
	}
	if err := d.Cut.LeaveObjects(ctx, m.ID); err != nil {
		return err
	}
	if _, err := cdccutover.Next(cdccutover.Finishing, cdccutover.EvFinished); err != nil {
		return cutProblem(err)
	}
	if _, err := d.Run.SystemTransition(ctx, m.ID, cdcmirror.Finished, "finished", in.Owner); err != nil {
		return cutStoreErr(err)
	}
	if err := d.Cut.CutoverEnds(ctx, m.ID, "finished", ""); err != nil {
		return err
	}
	_ = d.Run.AppendEvent(ctx, m.ID, "source_cleanup", "", map[string]any{"statements": sourceStatements(s)})
	return d.audit("cdc.finished", map[string]any{"mirrorId": m.ID, "owner": in.Owner})
}

// sourceStatements is what the administrator of the source may still do, printed and never run: the user the mirror used and, for PostgreSQL, a publication that was made by hand.
func sourceStatements(s cdcstore.Source) []string {
	out := []string{"DROP the user " + s.User + " and the grants that were made for the mirror, when nothing else uses them"}
	if s.Kind == "postgres" {
		out = append(out, "DROP any publication that was made by hand for the mirror (the slot and the publication that the product made are already dropped)")
	}
	return out
}

// dropForeignKeys removes the foreign keys that the cutover made (a cancel, and a request that asks again: the stream goes on while a cutover is open, and a foreign key on the
// target would make the applier meet its rows in an order the source never had, review of phase 24, H4).
func (d *Driver) dropForeignKeys(ctx context.Context, m cdcstore.Mirror, tc *pgx.Conn) error {
	fks, err := d.Cut.ListObjects(ctx, m.ID, "foreign_key")
	if err != nil {
		return err
	}
	for _, o := range fks {
		tbl, con, ok := strings.Cut(o.Name, "|")
		if !ok || o.Side != "target" {
			continue
		}
		q, err := sqlx.QualifiedIdent(strings.SplitN(tbl, ".", 2)[0], strings.SplitN(tbl, ".", 2)[1])
		if err != nil {
			return err
		}
		id, err := sqlx.NewIdent(con)
		if err != nil {
			return err
		}
		if _, err := tc.Exec(ctx, "ALTER TABLE "+q.String()+" DROP CONSTRAINT IF EXISTS "+id.String()); err != nil {
			return fmt.Errorf("removing the foreign key %s: %w", o.Name, err)
		}
		if err := d.Cut.PutObject(ctx, m.ID, "target", "foreign_key", o.Name, "dropped"); err != nil {
			return err
		}
	}
	return nil
}

// RecordProgress is the keeper's write of the record position (design section 22): it reads the progress row of a native mirror that is running and records its commit_seq, so
// that a target restored from an older backup (a row behind the record) is seen by the cutover's readiness check (progress_behind_record). It only moves forward.
func (d *Driver) RecordProgress(ctx context.Context, m cdcstore.Mirror) error {
	if d.Cut == nil || d.Target == nil {
		return nil
	}
	switch m.State {
	case "streaming", "degraded", "paused", "cutover":
	default:
		return nil
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return err
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	var seq int64
	var pos string
	if err := tc.QueryRow(ctx, `SELECT commit_seq, position::text FROM kingres_mirror.progress WHERE mirror_id = $1`, m.ID).Scan(&seq, &pos); err != nil {
		return fmt.Errorf("the progress row: %w", err)
	}
	return d.Cut.RecordProgress(ctx, m.ID, seq, json.RawMessage(pos))
}

// sameOptions says whether two requests chose the same things.
func sameOptions(a, b cutOptions) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// CutoverWritersActive is the answer to a foreign key violation of the applier while a cutover is open (review of phase 25 M7): a writer that was not stopped yet committed above the
// level, so the stream delivers rows in an order the source never had. The foreign keys that the cutover made are dropped, the cutover record says writers_active, and the
// applier goes on; the finish then finds the transaction above the level and refuses, and the administrator cancels the cutover and begins again once the writers are stopped.
func (d *Driver) CutoverWritersActive(ctx context.Context, mirrorID int64) error {
	if d.Cut == nil || d.Target == nil || d.Run == nil {
		return errors.New("cdcruntime: the cutover is not wired")
	}
	m, err := d.Run.GetMirror(ctx, mirrorID)
	if err != nil {
		return err
	}
	tc, err := d.Target(ctx, m.Database)
	if err != nil {
		return fmt.Errorf("the target: %w", err)
	}
	defer func() { _ = tc.Close(context.WithoutCancel(ctx)) }()
	if err := d.dropForeignKeys(ctx, m, tc); err != nil {
		return err
	}
	return d.Cut.UpdateCutover(ctx, mirrorID, cdcstore.CutoverUpdate{LastCode: "writers_active"})
}

// ownerRefused says whether a role may not become the owner of the mirrored tables: the roles of the cluster itself (kingres_*, among them the owner role of the mirror, which
// the finish drops) and the service role (review of phase 25 L7).
func (d *Driver) ownerRefused(owner string) bool {
	return strings.HasPrefix(strings.ToLower(owner), "kingres_") || (d.ServiceRole != "" && owner == d.ServiceRole)
}

// nullableSequenceColumns are the columns "schema.table|column" that a sequence belongs to, take NULL on the source and are no identity column on the target: PostgreSQL makes an identity
// only of a NOT NULL column. A target column that is one already (a mirror made by an older release) is left as it is and its sequence is set.
func (d *Driver) nullableSequenceColumns(ctx context.Context, m cdcstore.Mirror, p *cutPlan) (map[string]bool, error) {
	out := map[string]bool{}
	var tc *pgx.Conn
	defer func() {
		if tc != nil {
			_ = tc.Close(context.WithoutCancel(ctx))
		}
	}()
	for _, sq := range p.Cat.Sequences {
		rec, ok := p.ByName[sq.Table]
		if !ok || rec.State == "excluded" || rec.State == "released" {
			continue
		}
		for _, col := range p.Cat.Shapes[sq.Table].Columns {
			if col.Name != sq.Column || col.NotNull || col.Identity {
				continue
			}
			if tc == nil {
				var err error
				if tc, err = d.Target(ctx, m.Database); err != nil {
					return nil, fmt.Errorf("the target: %w", err)
				}
			}
			tq, err := sqlx.QualifiedIdent(rec.TargetSchema, rec.TargetTable)
			if err != nil {
				return nil, err
			}
			var identity bool
			err = tc.QueryRow(ctx, `SELECT attidentity <> '' FROM pg_catalog.pg_attribute WHERE attrelid = $1::pg_catalog.text::pg_catalog.regclass AND attname = $2 AND attnum > 0 AND NOT attisdropped`, tq.String(), sq.Column).Scan(&identity)
			if errors.Is(err, pgx.ErrNoRows) {
				continue // the column is not on the target
			}
			if err != nil {
				return nil, fmt.Errorf("the column %s of %s: %w", sq.Column, tq, err)
			}
			out[sq.Table+"|"+sq.Column] = !identity
		}
	}
	return out, nil
}
