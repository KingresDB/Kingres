// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package credsvc

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// AlertSurroundings is the alert of the check of the surroundings of a server's store (design 6.7): a directory or a file that is too wide, a symbolic link, a stale
// temp file. The key-location warning has its own kind.
const AlertSurroundings = "secretSurroundingsUnsafe"

// ReconcileResult says what a pass of the reconcile did.
type ReconcileResult struct {
	Pushed    int      // slots written to servers that were behind, missing or unreadable
	Forgotten int      // files removed from servers that are no longer in the audience
	Deleted   int      // tombstones written to servers that missed them
	Completed []string // ids whose interrupted activation was finished
	Adopted   []string // ids whose record was brought up to the generation of the files (an older system database was restored)
	Blocked   []string // ids that could not be brought level because the leader's own file is behind or unreadable
	Down      []string // servers that did not answer
}

// Reconcile compares every server's report with the records and brings the servers level, from the leader's own files (design 7.4). It runs at start, on a
// membership change and every minute on the manager leader. A server that is behind, missing or unreadable is pushed the active and the staged slot; a file that
// cannot be opened is moved aside first; a server that is not in the audience (or left it) has the file removed; a tombstone that a server missed is written; a
// rotation that a leader change interrupted is finished from the reports (never from the memory of the old leader). A server never asks another for a secret: there
// is no read call that a follower could make.
func (s *Service) Reconcile(ctx context.Context) (ReconcileResult, error) {
	if _, ok := fence.From(ctx); !ok {
		var term int64
		if s.Term != nil {
			if t, ok := s.Term(); ok {
				term = t
			}
		}
		ctx = fence.With(ctx, fence.Token{Task: ReconcileFenceTask, Epoch: term})
	}
	var res ReconcileResult
	recs, err := s.Records.List(ctx)
	if err != nil {
		return res, err
	}
	sv, err := s.Dir.Servers(ctx)
	if err != nil {
		return res, err
	}
	all := append([]string(nil), sv.All...)
	if !slices.Contains(all, s.Self) {
		all = append([]string{s.Self}, all...)
	}
	rep := s.readAll(ctx, all)
	for m := range rep.down {
		res.Down = append(res.Down, m)
	}
	sort.Strings(res.Down)
	want := map[partsched.OpenAlert]alertText{}
	sev := func(kind string) string {
		if kind == AlertSecretBindingMismatch {
			return "critical"
		}
		return "warning"
	}
	raise := func(kind, subject, msg string) {
		want[partsched.OpenAlert{Kind: kind, Subject: subject}] = alertText{sev(kind), msg}
	}
	srvSub := func(m, id string) string {
		return "server:" + api.SubjectEscape(m) + "|secret:" + api.SubjectEscape(id)
	}

	for _, rec := range recs {
		if rec.Deleted {
			s.reconcileDeleted(ctx, rec, all, rep, &res)
			continue
		}
		unlock := s.lock(rec.ID)
		rec = s.reconcileOne(ctx, rec, sv, all, rep, &res, raise, srvSub)
		unlock()
	}
	for m, sr := range rep.by {
		for _, f := range sr.Findings {
			switch f.Code {
			case secretstore.FindKeyLocation:
				raise(AlertSecretKeyLocation, "server:"+api.SubjectEscape(m), fmt.Sprintf("On server %s the key of the secrets lies beside the sealed files below a path that a file backup of the product carries; set secrets.keyFile to a file outside it.", m))
			case secretstore.FindKeyUnread:
				// reported as unreadable per secret below; nothing more here
			default:
				raise(AlertSurroundings, "server:"+api.SubjectEscape(m)+"|"+f.Code, fmt.Sprintf("On server %s the store of the secrets is not as it must be (%s).", m, f.Code))
			}
		}
	}
	states := map[secretstore.Kind]map[string]int{}
	for _, rec := range recs {
		if rec.Deleted {
			continue
		}
		if states[rec.Kind] == nil {
			states[rec.Kind] = map[string]int{}
		}
		for _, m := range sv.AudienceServers(secretstore.AudienceOf(rec.Kind)) {
			if rep.down[m] != nil {
				states[rec.Kind][StateUnreachable]++
				continue
			}
			r, found := reportOf(rep.by[m], rec.ID)
			states[rec.Kind][stateOf(rec, rep.by[m], found, r)]++
		}
	}
	s.met.setStates(states)
	if err := s.syncAlerts(ctx, want, rep.down); err != nil {
		return res, err
	}
	return res, nil
}

type alertText struct{ sev, msg string }

// syncAlerts raises what is wanted and clears the open alerts of the kinds that the reconcile owns that are no longer wanted. The alerts of a server that did not
// answer are left as they are.
func (s *Service) syncAlerts(ctx context.Context, want map[partsched.OpenAlert]alertText, down map[string]error) error {
	if s.Alerts == nil {
		return nil
	}
	open, err := s.Alerts.Open(ctx, AlertKinds())
	if err != nil {
		return err
	}
	var first error
	keys := make([]partsched.OpenAlert, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Kind != keys[j].Kind {
			return keys[i].Kind < keys[j].Kind
		}
		return keys[i].Subject < keys[j].Subject
	})
	for _, k := range keys {
		if err := s.Alerts.Raise(ctx, k.Kind, want[k].sev, k.Subject, want[k].msg); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		if _, ok := want[a]; ok {
			continue
		}
		if a.Kind == AlertSecretReadableByRole {
			continue // owned by CheckRoles
		}
		skip := false
		for m := range down {
			if len(a.Subject) >= len("server:"+api.SubjectEscape(m)) && a.Subject[:len("server:"+api.SubjectEscape(m))] == "server:"+api.SubjectEscape(m) {
				skip = true
			}
		}
		if skip {
			continue
		}
		if err := s.Alerts.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Service) reconcileDeleted(ctx context.Context, rec Record, all []string, rep reports, res *ReconcileResult) {
	for _, m := range all {
		sr, ok := rep.by[m]
		if !ok {
			continue
		}
		r, found := reportOf(sr, rec.ID)
		if found && (r.Active.Gen != 0 || r.Staged.Gen != 0 || r.Tombstone < rec.TombstoneGen) {
			if err := s.node(m).Delete(ctx, rec.ID, rec.TombstoneGen); err == nil {
				res.Deleted++
			}
		} else if !found {
			// a server that never had a file and no tombstone: write the tombstone so that an old file cannot come back
			if err := s.node(m).Delete(ctx, rec.ID, rec.TombstoneGen); err == nil {
				res.Deleted++
			}
		}
	}
}

func (s *Service) reconcileOne(ctx context.Context, rec Record, sv Servers, all []string, rep reports, res *ReconcileResult,
	raise func(kind, subject, msg string), srvSub func(m, id string) string) Record {
	members := sv.AudienceServers(secretstore.AudienceOf(rec.Kind))
	if !slices.Contains(members, s.Self) {
		members = append(members, s.Self)
	}
	leader, leaderHas := reportOf(rep.by[s.Self], rec.ID)
	if rep.down[s.Self] != nil {
		leaderHas = false
	}

	// 1. the files win over an older system database (a restore): bring the record up to the leader's own generation
	if leaderHas && leader.Active.Readable && leader.Active.Gen > rec.ActiveGen && leader.Active.BindingDigest == rec.BindingDigest {
		rec.ActiveGen, rec.ActiveToken = leader.Active.Gen, leader.Active.Token
		rec.MaxGen = max(rec.MaxGen, leader.Active.Gen, leader.Staged.Gen)
		if rec.StagedGen <= rec.ActiveGen {
			rec.StagedGen, rec.StagedToken = 0, ""
		}
		if err := s.Records.Put(ctx, &rec); err == nil {
			res.Adopted = append(res.Adopted, rec.ID)
		}
	}

	// 2. an activation that a leader change interrupted: some server already holds the staged generation as its active one
	if rec.StagedGen > 0 {
		started := leaderHas && leader.Active.Readable && leader.Active.Gen == rec.StagedGen && leader.Active.Token == rec.StagedToken
		for _, m := range members {
			if r, ok := reportOf(rep.by[m], rec.ID); ok && r.Active.Readable && r.Active.Gen == rec.StagedGen && r.Active.Token == rec.StagedToken {
				started = true
			}
		}
		if started {
			if leaderHas && leader.Staged.Readable && leader.Staged.Gen == rec.StagedGen && leader.Active.Gen < rec.StagedGen {
				if err := s.Local.Promote(ctx, rec.ID, rec.StagedGen); err == nil {
					leader.Active, leader.Staged = leader.Staged, secretstore.SlotReport{Readable: true}
				}
			}
			if leader.Active.Gen == rec.StagedGen {
				rec.ActiveGen, rec.ActiveToken, rec.StagedGen, rec.StagedToken = rec.StagedGen, rec.StagedToken, 0, ""
				if err := s.Records.Put(ctx, &rec); err == nil {
					res.Completed = append(res.Completed, rec.ID)
				}
			}
		}
	}

	// 3. the leader's own file is the source of every push: when it is behind or cannot be opened nothing is pushed, and the secret is named
	leaderOK := leaderHas && ((rec.ActiveGen == 0 || (leader.Active.Readable && leader.Active.Gen == rec.ActiveGen)) &&
		(rec.StagedGen == 0 || (leader.Staged.Readable && leader.Staged.Gen == rec.StagedGen) || leader.Active.Gen == rec.StagedGen))
	if !leaderOK && (rec.ActiveGen > 0 || rec.StagedGen > 0) {
		res.Blocked = append(res.Blocked, rec.ID)
	}

	// 4. every server of the audience
	missingEverywhere := rec.ActiveGen > 0
	for _, m := range members {
		if rep.down[m] != nil {
			continue
		}
		sr := rep.by[m]
		r, found := reportOf(sr, rec.ID)
		st := stateOf(rec, sr, found, r)
		if found && (r.Active.KeyUnavailable || r.Staged.KeyUnavailable) {
			// the key of that server is away (an external key file that is missing, a lost key): its files are not damaged. Nothing is removed or pushed; the alert says it.
			raise(AlertSecretUnreadable, srvSub(m, rec.ID), fmt.Sprintf("Server %s cannot read its key, so it cannot open its file of the secret %s; its files are kept, and the secret works again when the key is back.", m, rec.ID))
			missingEverywhere = false
			continue
		}
		if st != StateMissing {
			missingEverywhere = false
		}
		switch st {
		case StateBehind, StateMissing, StateUnreadable, StateBindingMismatch:
			if !leaderOK || m == s.Self {
				break
			}
			if st == StateUnreadable || st == StateBindingMismatch {
				// the old file is moved aside; the push below puts the right one in its place
				_ = s.node(m).Forget(ctx, rec.ID)
				found, r = false, secretstore.Report{}
			}
			res.Pushed += s.push(ctx, rec, m, r, found)
			if st == StateBindingMismatch {
				// a server whose file does not carry the record's binding is an alarm even after the push: someone changed the file or the record
				raise(AlertSecretBindingMismatch, srvSub(m, rec.ID), fmt.Sprintf("On server %s the secret %s did not carry the binding of its record; it was pushed again. Find out who changed the file or the record.", m, rec.ID))
			}
		case StateStaged, StateOK:
			// a staged generation that a server lacks is pushed too
			if leaderOK && rec.StagedGen > 0 && m != s.Self && (!found || r.Staged.Gen != rec.StagedGen) && r.Active.Gen < rec.StagedGen {
				res.Pushed += s.pushSlot(ctx, rec, m, secretstore.SlotStaged)
			}
		}
		// the alert of the state before the push: it clears at the next pass when the push worked
		switch st {
		case StateBehind:
			raise(AlertSecretBehind, srvSub(m, rec.ID), fmt.Sprintf("Server %s holds the secret %s older than its record; the leader pushes it again.", m, rec.ID))
		case StateUnreadable:
			raise(AlertSecretUnreadable, srvSub(m, rec.ID), fmt.Sprintf("Server %s cannot open its file of the secret %s (the key is missing or the file is damaged); the leader pushes it again.", m, rec.ID))
		case StateBindingMismatch:
			raise(AlertSecretBindingMismatch, srvSub(m, rec.ID), fmt.Sprintf("On server %s the binding of the secret %s is not the binding of its record, or a user refused to use it for another place.", m, rec.ID))
		}
		if sr2, ok := rep.by[m]; ok && slices.Contains(sr2.Mismatches, rec.ID) && st != StateBindingMismatch {
			raise(AlertSecretBindingMismatch, srvSub(m, rec.ID), fmt.Sprintf("A user on server %s refused to use the secret %s for a place other than its binding.", m, rec.ID))
		}
	}
	if missingEverywhere && len(members) > 0 {
		raise(AlertSecretMissing, "secret:"+api.SubjectEscape(rec.ID), fmt.Sprintf("No server holds the secret %s (a restored cluster has no secrets): enter it again at its owner.", rec.ID))
	}

	// 5. servers outside the audience that hold the file lose it
	for _, m := range all {
		if slices.Contains(members, m) || rep.down[m] != nil {
			continue
		}
		if r, ok := reportOf(rep.by[m], rec.ID); ok && (r.Active.Gen != 0 || r.Staged.Gen != 0 || !r.Active.Readable || !r.Staged.Readable) {
			if err := s.node(m).Forget(ctx, rec.ID); err == nil {
				res.Forgotten++
			}
		}
	}
	return rec
}

// push writes the active slot (and the staged one) of the leader to a server that is behind. The leader's file is the source.
func (s *Service) push(ctx context.Context, rec Record, server string, have secretstore.Report, found bool) int {
	n := 0
	if rec.ActiveGen > 0 {
		n += s.pushSlot(ctx, rec, server, secretstore.SlotActive)
	}
	if rec.StagedGen > 0 && (!found || have.Staged.Gen != rec.StagedGen) {
		n += s.pushSlot(ctx, rec, server, secretstore.SlotStaged)
	}
	return n
}

func (s *Service) pushSlot(ctx context.Context, rec Record, server, slot string) int {
	d, err := s.Local.slotOf(rec.ID, slot)
	if err != nil {
		return 0
	}
	w := wireOf(d, slot)
	d.Fields.Wipe()
	defer wipeWire(w)
	start := time.Now()
	_, err = s.node(server).Put(ctx, w)
	s.met.observePush(time.Since(start))
	if err != nil {
		return 0
	}
	return 1
}

// CheckRoles raises secretReadableByDbRole for each database role that can read the files of the store (design 6.7) and clears the alert of a role that no longer can.
// The roles that KingresDB makes never hold those rights; a superuser that the administrator made on purpose is listed, not refused.
func (s *Service) CheckRoles(ctx context.Context) error {
	if s.DBRoles == nil || s.Alerts == nil {
		return nil
	}
	roles, err := s.DBRoles(ctx)
	if err != nil {
		return err // the alerts stay as they are
	}
	open, err := s.Alerts.Open(ctx, []string{AlertSecretReadableByRole})
	if err != nil {
		return err
	}
	have := map[string]bool{}
	var first error
	for _, r := range roles {
		sub := "role:" + api.SubjectEscape(r)
		have[sub] = true
		msg := fmt.Sprintf("The database role %s can read the files of the secrets store, because the instances run as the same operating-system user as the control plane. Keep the number of such roles small.", r)
		if err := s.Alerts.Raise(ctx, AlertSecretReadableByRole, "warning", sub, msg); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		if !have[a.Subject] {
			if err := s.Alerts.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}
