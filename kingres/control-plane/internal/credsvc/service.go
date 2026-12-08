// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// Service is the leader's side. Every method that writes runs on the manager leader only (the callers are the owner tasks and the reconcile loop, which run there);
// the internal API accepts the calls to the other servers from the leader alone.
type Service struct {
	Self    string
	Local   *Local
	Peers   Peers
	Dir     Directory
	Records RecordStore
	Owners  Owners
	Alerts  partsched.Alerts
	// Audit records an event of the store (nil: none). It is given ids, kinds and codes, never a value.
	Audit func(ctx context.Context, e Event)
	// DBRoles lists the database roles that can read the files of the store because the instances run as the service user: a superuser, or a member of
	// pg_read_server_files or pg_execute_server_program, other than the roles of the service itself (design 6.7).
	DBRoles func(ctx context.Context) ([]string, error)
	// Now is the clock (default time.Now).
	Now func() time.Time

	locks sync.Map
	met   metrics
	// Term returns the term of the scheduler of this server (false: none); it is the epoch of the fence of a call that is not a step of a task.
	Term func() (int64, bool)
}

// fenced gives a call the fence that every write of the store needs: a call inside a task run keeps the token of the run, any other call carries the token of the
// operation under the term of this leader, so that a leader that was overtaken is refused by the servers (M1, H-A of the reviews).
func (s *Service) fenced(ctx context.Context) context.Context {
	if _, ok := fence.From(ctx); ok {
		return ctx
	}
	var term int64
	if s.Term != nil {
		if t, ok := s.Term(); ok {
			term = t
		}
	}
	return fence.With(ctx, fence.Token{Task: OpFenceTask, Epoch: term})
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// AuditEvent lets the owners and the tasks that run beside the service write an event of the store with the same hook.
func (s *Service) AuditEvent(ctx context.Context, e Event) { s.audit(ctx, e) }

func (s *Service) audit(ctx context.Context, e Event) {
	if s.Audit != nil {
		s.Audit(ctx, e)
	}
}

// lock is the exclusion of one secret (the subject secret:<id> of the owner tasks, design 7.2).
func (s *Service) lock(id string) func() {
	v, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

func (s *Service) node(server string) Node {
	if server == s.Self {
		return s.Local
	}
	return s.Peers.Node(server)
}

// audience is the servers that hold a secret of the kind, this one always among them: the file of the leader is the source of every push.
func (s *Service) audience(ctx context.Context, k secretstore.Kind) (members []string, all []string, err error) {
	sv, err := s.Dir.Servers(ctx)
	if err != nil {
		return nil, nil, err
	}
	members = sv.AudienceServers(secretstore.AudienceOf(k))
	if !slices.Contains(members, s.Self) {
		members = append([]string{s.Self}, members...)
	}
	all = append([]string(nil), sv.All...)
	if !slices.Contains(all, s.Self) {
		all = append([]string{s.Self}, all...)
	}
	return members, all, nil
}

func sorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

// ------------------------------------------------------------------ stage, check, activate

// StageRequest is the write of a new generation of a secret by its owner.
type StageRequest struct {
	// ID is empty for a new secret (an id is made) or the id of an existing one (a rotation).
	ID      string
	Kind    secretstore.Kind
	Owner   OwnerRef
	Binding secretstore.Binding
	Fields  secretstore.Fields
	Actor   string
}

// Staged is the result of a stage: the record and what each server answered.
type Staged struct {
	Record  Record
	Servers map[string]string // ok, unreachable or refused
}

// Stage seals the new generation into the staged slot of every server of the audience (design 8.1 step 1) and records it. Nothing is used yet. A server that cannot
// be reached or refuses blocks the call and is named (*ServersError); the generation stays staged where it was written and the reconcile completes it. The fields
// are held in memory for this call only.
func (s *Service) Stage(ctx context.Context, req StageRequest) (Staged, error) {
	ctx = s.fenced(ctx)
	res := Staged{Servers: map[string]string{}}
	if !secretstore.KindAvailable(req.Kind) {
		return res, ErrKindUnavailable
	}
	if req.Binding == nil || req.Binding.SecretKind() != req.Kind {
		return res, secretstore.ErrWrongKind
	}
	if err := secretstore.ValidateFields(req.Kind, req.Binding, req.Fields); err != nil {
		return res, err
	}
	canon, err := req.Binding.Canonical()
	if err != nil {
		return res, err
	}
	digest := secretstore.BindingDigest(canon)
	// The binding is the owner's: a secret is written only for the place that its owner record names (design 7.2, R-C1).
	if s.Owners == nil {
		return res, ErrNoOwners
	}
	ob, err := s.Owners.Binding(ctx, req.Owner, req.Kind)
	if err != nil {
		return res, err
	}
	if oc, err := ob.Canonical(); err != nil || oc != canon {
		return res, ErrOwnerBinding
	}
	id := req.ID
	if id == "" {
		if id, err = secretstore.NewID(); err != nil {
			return res, err
		}
	} else if !secretstore.ValidID(id) {
		return res, secretstore.ErrBadID
	}
	defer s.lock(id)()
	rec, have, err := s.Records.Get(ctx, id)
	if err != nil {
		return res, err
	}
	switch {
	case have && rec.Deleted:
		return res, ErrDeleted
	case have && (rec.Kind != req.Kind || rec.BindingDigest != digest):
		return res, ErrBindingChange
	case have && rec.OwnerKind != "" && (rec.OwnerKind != req.Owner.Kind || rec.OwnerID != req.Owner.ID):
		return res, ErrOwnerChange
	case !have:
		rec = Record{ID: id, Kind: req.Kind, Audience: secretstore.AudienceOf(req.Kind), BindingDigest: digest}
	}
	rec.OwnerKind, rec.OwnerID = req.Owner.Kind, req.Owner.ID
	members, _, err := s.audience(ctx, req.Kind)
	if err != nil {
		return res, err
	}
	token, err := secretstore.VersionToken()
	if err != nil {
		return res, err
	}
	gen := rec.MaxGen + 1
	// The record goes first: a generation is never used twice, not even by a stage that fails half way, and the receivers find the record they compare with.
	rec.MaxGen, rec.StagedGen, rec.StagedToken = gen, gen, token
	rec.UpdatedAt, rec.UpdatedBy = s.now(), req.Actor
	if err := s.Records.Put(ctx, &rec); err != nil {
		return res, err
	}
	w := PutWire{ID: id, Kind: req.Kind, Slot: secretstore.SlotStaged, Gen: gen, Binding: canon, Token: token, Fields: map[string]WireSecret{}}
	for n, v := range req.Fields {
		w.Fields[n] = WireSecret(append([]byte(nil), v.Bytes()...))
	}
	defer wipeWire(w)
	// the leader's own file first: it is the source of every later push
	var blocked []string
	why := map[string]string{}
	for _, m := range orderedFirst(members, s.Self) {
		start := time.Now()
		_, err := s.node(m).Put(ctx, w)
		s.met.observePush(time.Since(start))
		switch {
		case err == nil:
			res.Servers[m] = "ok"
		case isRefusal(err):
			res.Servers[m] = "refused"
			why[m] = "refused: " + err.Error()
			blocked = append(blocked, m)
		default:
			res.Servers[m] = "unreachable"
			why[m] = "unreachable"
			blocked = append(blocked, m)
		}
		if m == s.Self && err != nil {
			break // without the leader's own file nothing can be pushed again later
		}
	}
	res.Record = rec
	code := "ok"
	if len(blocked) > 0 {
		code = "blocked"
	}
	s.audit(ctx, Event{Action: ActionStage, ID: id, Kind: req.Kind, Owner: req.Owner, Gen: gen, Servers: sorted(members), Actor: req.Actor, Result: code})
	if len(blocked) > 0 {
		return res, &ServersError{Op: "stage", Servers: sorted(blocked), Why: why}
	}
	return res, nil
}

func orderedFirst(in []string, first string) []string {
	out := []string{first}
	for _, m := range in {
		if m != first {
			out = append(out, m)
		}
	}
	return out
}

// isRefusal tells a server that answered no from a server that did not answer: the transport marks the second with ErrUnreachable.
func isRefusal(err error) bool { return !errors.Is(err, ErrUnreachable) }

// ErrUnreachable is what a Node returns when the server did not answer (a refused connection, a timeout). Anything else is the server's own refusal.
var ErrUnreachable = errors.New("credsvc: the server did not answer")

// CheckFunc is the check of a staged value against the real system (design 8.1 step 2), made by the owner from the leader with the new value in memory: for
// backup.s3 a write and delete of a probe object and a list, for transfer.connection the connection test. A failed check leaves the old value in force.
type CheckFunc func(ctx context.Context, rec Record, fields secretstore.Fields) error

// Rotate is the three steps in one call: stage, check, activate. When the check fails the staged generation stays staged (the administrator can try again or
// discard it) and the error is ErrCheckFailed.
func (s *Service) Rotate(ctx context.Context, req StageRequest, check CheckFunc) (Record, error) {
	st, err := s.Stage(ctx, req)
	if err != nil {
		return st.Record, err
	}
	if check != nil {
		if cerr := check(ctx, st.Record, req.Fields); cerr != nil {
			s.audit(ctx, Event{Action: ActionStage, ID: st.Record.ID, Kind: st.Record.Kind, Owner: req.Owner, Gen: st.Record.StagedGen, Actor: req.Actor, Result: "check_failed"})
			return st.Record, fmt.Errorf("%w", ErrCheckFailed)
		}
	}
	return s.Activate(ctx, req.Actor, st.Record.ID, st.Record.StagedGen)
}

// Activate promotes the staged generation on every server of the audience and then records it. It needs every server to report the staged generation with the token
// of the record (a server that is behind, down or holds another staged generation blocks, and is named). A rotation that a leader change interrupted is finished by
// Reconcile from the reports of the servers.
func (s *Service) Activate(ctx context.Context, actor, id string, gen int64) (Record, error) {
	ctx = s.fenced(ctx)
	defer s.lock(id)()
	rec, have, err := s.Records.Get(ctx, id)
	if err != nil {
		return rec, err
	}
	if !have || rec.Deleted {
		return rec, ErrNotFound
	}
	if rec.StagedGen == 0 {
		return rec, ErrNothingToActivate
	}
	if rec.StagedGen != gen {
		return rec, ErrNothingStaged
	}
	members, _, err := s.audience(ctx, rec.Kind)
	if err != nil {
		return rec, err
	}
	var blocked []string
	for _, m := range members {
		sr, err := s.node(m).Report(ctx)
		if err != nil {
			blocked = append(blocked, m)
			continue
		}
		r, ok := reportOf(sr, id)
		if !ok || !(r.Staged.Readable && r.Staged.Gen == gen && r.Staged.Token == rec.StagedToken) && !(r.Active.Readable && r.Active.Gen == gen && r.Active.Token == rec.StagedToken) {
			blocked = append(blocked, m)
		}
	}
	if len(blocked) > 0 {
		s.audit(ctx, Event{Action: ActionActivate, ID: id, Kind: rec.Kind, Gen: gen, Servers: sorted(blocked), Actor: actor, Result: "blocked"})
		return rec, &ServersError{Op: "activate", Servers: sorted(blocked)}
	}
	for _, m := range orderedFirst(members, s.Self) {
		if err := s.node(m).Promote(ctx, id, gen); err != nil {
			blocked = append(blocked, m)
		}
	}
	if len(blocked) > 0 {
		// some servers promoted and some did not: the reconcile finishes it from the reports (an active slot of this generation is the sign)
		s.audit(ctx, Event{Action: ActionActivate, ID: id, Kind: rec.Kind, Gen: gen, Servers: sorted(blocked), Actor: actor, Result: "partial"})
		return rec, &ServersError{Op: "activate", Servers: sorted(blocked)}
	}
	rec.ActiveGen, rec.ActiveToken, rec.StagedGen, rec.StagedToken = gen, rec.StagedToken, 0, ""
	rec.UpdatedAt, rec.UpdatedBy = s.now(), actor
	if err := s.Records.Put(ctx, &rec); err != nil {
		return rec, err
	}
	s.audit(ctx, Event{Action: ActionActivate, ID: id, Kind: rec.Kind, Owner: OwnerRef{Kind: rec.OwnerKind, ID: rec.OwnerID}, Gen: gen, Servers: sorted(members), Actor: actor, Result: "ok"})
	return rec, nil
}

// Discard drops a staged generation that was not activated, on every server of the audience.
func (s *Service) Discard(ctx context.Context, actor, id string, gen int64) (Record, error) {
	ctx = s.fenced(ctx)
	defer s.lock(id)()
	rec, have, err := s.Records.Get(ctx, id)
	if err != nil {
		return rec, err
	}
	if !have || rec.Deleted {
		return rec, ErrNotFound
	}
	if rec.StagedGen == 0 || (gen != 0 && rec.StagedGen != gen) {
		return rec, ErrNothingStaged
	}
	members, _, err := s.audience(ctx, rec.Kind)
	if err != nil {
		return rec, err
	}
	var blocked []string
	for _, m := range members {
		if err := s.node(m).Discard(ctx, id, rec.StagedGen); err != nil {
			blocked = append(blocked, m)
		}
	}
	if len(blocked) > 0 {
		return rec, &ServersError{Op: "discard", Servers: sorted(blocked)}
	}
	g := rec.StagedGen
	rec.StagedGen, rec.StagedToken = 0, ""
	rec.UpdatedAt, rec.UpdatedBy = s.now(), actor
	if err := s.Records.Put(ctx, &rec); err != nil {
		return rec, err
	}
	s.audit(ctx, Event{Action: ActionDiscard, ID: id, Kind: rec.Kind, Gen: g, Servers: sorted(members), Actor: actor, Result: "ok"})
	return rec, nil
}

// ------------------------------------------------------------------ deletion

// Deleted is the result of a delete: the servers that still hold the secret (down servers get the tombstone from the reconcile).
type Deleted struct {
	TombstoneGen int64
	StillHolding []string
}

// Delete writes a tombstone generation to every server and removes the sealed files (design 8.2). It is refused while an owner record references the secret. A server
// that is down gets the tombstone by generation later and never brings the old file back; the call returns the servers that still hold the secret.
func (s *Service) Delete(ctx context.Context, actor, id string) (Deleted, error) {
	ctx = s.fenced(ctx)
	defer s.lock(id)()
	rec, have, err := s.Records.Get(ctx, id)
	if err != nil {
		return Deleted{}, err
	}
	if !have || rec.Deleted {
		return Deleted{}, ErrNotFound
	}
	if s.Owners != nil {
		refs, err := s.Owners.References(ctx, id)
		if err != nil {
			return Deleted{}, err
		}
		if len(refs) > 0 {
			s.audit(ctx, Event{Action: ActionDelete, ID: id, Kind: rec.Kind, Actor: actor, Result: "referenced"})
			return Deleted{}, &ReferencedError{Owners: refs}
		}
	}
	_, all, err := s.audience(ctx, rec.Kind)
	if err != nil {
		return Deleted{}, err
	}
	rec.Deleted, rec.TombstoneGen = true, rec.MaxGen+1
	rec.MaxGen = rec.TombstoneGen
	rec.ActiveGen, rec.StagedGen, rec.ActiveToken, rec.StagedToken = 0, 0, "", ""
	rec.UpdatedAt, rec.UpdatedBy = s.now(), actor
	if err := s.Records.Put(ctx, &rec); err != nil {
		return Deleted{}, err
	}
	out := Deleted{TombstoneGen: rec.TombstoneGen}
	for _, m := range orderedFirst(all, s.Self) {
		if err := s.node(m).Delete(ctx, id, rec.TombstoneGen); err != nil {
			out.StillHolding = append(out.StillHolding, m)
		}
	}
	sort.Strings(out.StillHolding)
	s.audit(ctx, Event{Action: ActionDelete, ID: id, Kind: rec.Kind, Owner: OwnerRef{Kind: rec.OwnerKind, ID: rec.OwnerID}, Gen: rec.TombstoneGen, Servers: sorted(all), Actor: actor, Result: "ok"})
	return out, nil
}

// ------------------------------------------------------------------ views

// The per-server states of a secret (design 9.2).
const (
	StateOK              = "ok"
	StateBehind          = "behind"
	StateMissing         = "missing"
	StateUnreadable      = "unreadable"
	StateBindingMismatch = "bindingMismatch"
	StateUnreachable     = "unreachable"
	StateStaged          = "staged"
)

// ServerState is one server's state of one secret.
type ServerState struct {
	ServerID  string
	State     string
	ActiveGen int64
	StagedGen int64
}

// View is a record with its per-server states and the servers whose secret is due for rotation. No value.
type View struct {
	Record    Record
	Servers   []ServerState
	Reminders []string
}

func reportOf(sr ServerReport, id string) (secretstore.Report, bool) {
	for _, r := range sr.Reports {
		if r.ID == id {
			return r, true
		}
	}
	return secretstore.Report{}, false
}

// stateOf compares one server's report with the record.
func stateOf(rec Record, sr ServerReport, found bool, r secretstore.Report) string {
	if !found {
		if rec.ActiveGen == 0 && rec.StagedGen == 0 {
			return StateOK
		}
		return StateMissing
	}
	if rec.ActiveGen == 0 {
		switch {
		case !r.Staged.Readable:
			return StateUnreadable
		case r.Staged.Gen == rec.StagedGen && rec.StagedGen > 0:
			return StateStaged
		case r.Staged.Gen == 0 && r.Active.Gen == 0:
			return StateMissing
		}
		return StateBehind
	}
	switch {
	case !r.Active.Readable:
		return StateUnreadable
	case r.Active.Gen == 0:
		return StateMissing
	case r.Active.Gen < rec.ActiveGen:
		return StateBehind
	case r.Active.BindingDigest != rec.BindingDigest || slices.Contains(sr.Mismatches, rec.ID):
		return StateBindingMismatch
	}
	return StateOK
}

type reports struct {
	by   map[string]ServerReport
	down map[string]error
}

func (s *Service) readAll(ctx context.Context, servers []string) reports {
	out := reports{by: map[string]ServerReport{}, down: map[string]error{}}
	for _, m := range servers {
		sr, err := s.node(m).Report(ctx)
		if err != nil {
			out.down[m] = err
			continue
		}
		out.by[m] = sr
	}
	return out
}

func (s *Service) view(rec Record, members []string, rep reports, due map[string][]string) View {
	v := View{Record: rec, Reminders: due[rec.ID]}
	for _, m := range sorted(members) {
		st := ServerState{ServerID: m}
		if err, down := rep.down[m]; down && err != nil {
			st.State = StateUnreachable
			v.Servers = append(v.Servers, st)
			continue
		}
		sr := rep.by[m]
		r, found := reportOf(sr, rec.ID)
		st.State = stateOf(rec, sr, found, r)
		if found {
			st.ActiveGen, st.StagedGen = max(r.Active.Gen, 0), max(r.Staged.Gen, 0)
		}
		v.Servers = append(v.Servers, st)
	}
	return v
}

// List is listSecrets: every record that is not deleted with the state of every server of its audience. No value, no digest of any value.
func (s *Service) List(ctx context.Context) ([]View, error) {
	recs, err := s.Records.List(ctx)
	if err != nil {
		return nil, err
	}
	sv, err := s.Dir.Servers(ctx)
	if err != nil {
		return nil, err
	}
	all := sv.All
	if !slices.Contains(all, s.Self) {
		all = append([]string{s.Self}, all...)
	}
	rep := s.readAll(ctx, all)
	due := s.pendingReminders(ctx)
	var out []View
	for _, r := range recs {
		if r.Deleted {
			continue
		}
		members := sv.AudienceServers(secretstore.AudienceOf(r.Kind))
		if !slices.Contains(members, s.Self) {
			members = append(members, s.Self)
		}
		out = append(out, s.view(r, members, rep, due))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Record.ID < out[j].Record.ID })
	return out, nil
}

// Get is getSecret.
func (s *Service) Get(ctx context.Context, id string) (View, error) {
	rec, have, err := s.Records.Get(ctx, id)
	if err != nil {
		return View{}, err
	}
	if !have || rec.Deleted {
		return View{}, ErrNotFound
	}
	members, _, err := s.audience(ctx, rec.Kind)
	if err != nil {
		return View{}, err
	}
	return s.view(rec, members, s.readAll(ctx, members), s.pendingReminders(ctx)), nil
}

// AuditUse writes the one `secret.use` entry of a task (design 9.1, R-M4): the task id and the ids it opened, and brings lastUsedAt of the records up. The helper's
// many calls are a counter and a last-used time, not audit rows.
func (s *Service) AuditUse(ctx context.Context, actor string, taskID int64, ids []string) {
	if len(ids) == 0 {
		return
	}
	for _, id := range ids {
		_ = s.Records.Touch(ctx, id, s.now()) // one UPDATE: it cannot undo a deletion or a rotation that is running
	}
	s.audit(ctx, Event{Action: ActionUse, Actor: actor, TaskID: taskID, IDs: sorted(ids), Result: "ok"})
}

// ------------------------------------------------------------------ removal of a server and the reminders

// ReminderSubject is the subject of the alert secretRotationDue: secret:<id>|server:<id>, the pattern of ldapBindPasswordChangeDue.
func ReminderSubject(id, server string) string {
	return "secret:" + api.SubjectEscape(id) + "|server:" + api.SubjectEscape(server)
}

func (s *Service) pendingReminders(ctx context.Context) map[string][]string {
	out := map[string][]string{}
	if s.Alerts == nil {
		return out
	}
	open, err := s.Alerts.Open(ctx, []string{AlertSecretRotationDue})
	if err != nil {
		return out
	}
	for _, a := range open {
		parts := strings.Split(a.Subject, "|")
		if len(parts) != 2 {
			continue
		}
		id, ok1 := strings.CutPrefix(parts[0], "secret:")
		srv, ok2 := strings.CutPrefix(parts[1], "server:")
		if ok1 && ok2 {
			id = api.SubjectUnescape(id)
			out[id] = append(out[id], api.SubjectUnescape(srv))
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

// ServerRemoved is the step of remove_node and leaveCluster (design 8.2): when the server can be reached it is told to remove its store (files and key), and for
// every secret that it held one alert secretRotationDue is raised, which stays until the administrator confirms that the secret was changed at the external
// system. When the server cannot be reached the same alerts are raised, and the result says the files may still exist there. The reminder is not the control; the
// rotation is. wasMapGroup says whether the server held the secrets of the map group.
func (s *Service) ServerRemoved(ctx context.Context, actor, server string, wasMapGroup bool) (wiped bool, err error) {
	ctx = s.fenced(ctx)
	if server == s.Self {
		return false, errors.New("credsvc: the leader is not removed by itself")
	}
	wiped = s.node(server).Wipe(ctx) == nil
	recs, err := s.Records.List(ctx)
	if err != nil {
		return wiped, err
	}
	var first error
	for _, r := range recs {
		if r.Deleted || (r.ActiveGen == 0 && r.StagedGen == 0) {
			continue
		}
		if secretstore.AudienceOf(r.Kind) == secretstore.AudienceMapGroup && !wasMapGroup {
			continue
		}
		if s.Alerts != nil {
			msg := fmt.Sprintf("Server %s held the secret %s and was removed: change that secret at the external system and confirm it here, because the old value may still exist on that server.", server, r.ID)
			if !wiped {
				msg = fmt.Sprintf("Server %s held the secret %s and was removed without being reached: its files may still exist, so change that secret at the external system and confirm it here.", server, r.ID)
			}
			if err := s.Alerts.Raise(ctx, AlertSecretRotationDue, "warning", ReminderSubject(r.ID, server), msg); err != nil && first == nil {
				first = err
			}
		}
	}
	res := "ok"
	if !wiped {
		res = "not_reached"
	}
	s.audit(ctx, Event{Action: ActionDelete, Servers: []string{server}, Actor: actor, Result: "server_removed_" + res, Detail: "store wipe"})
	return wiped, first
}

// ConfirmRotated clears the reminders of a secret (for one server, or for every server with an empty server id) once the administrator has changed it at the
// external system. It returns the servers that were cleared.
func (s *Service) ConfirmRotated(ctx context.Context, id, server string) ([]string, error) {
	if s.Alerts == nil {
		return nil, nil
	}
	open, err := s.Alerts.Open(ctx, []string{AlertSecretRotationDue})
	if err != nil {
		return nil, err
	}
	var cleared []string
	for _, a := range open {
		if !strings.HasPrefix(a.Subject, "secret:"+api.SubjectEscape(id)+"|server:") {
			continue
		}
		srv := api.SubjectUnescape(strings.TrimPrefix(a.Subject[strings.Index(a.Subject, "|")+1:], "server:"))
		if server != "" && srv != server {
			continue
		}
		if err := s.Alerts.Clear(ctx, a.Kind, a.Subject); err != nil {
			return cleared, err
		}
		cleared = append(cleared, srv)
	}
	sort.Strings(cleared)
	return cleared, nil
}
