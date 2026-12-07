// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerwitness

import (
	"context"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerround"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// wanted is an alert that should be open.
type wanted struct{ Kind, Subject, Severity, Message string }

func dbSubject(db string) string { return "database:" + api.SubjectEscape(db) }

func witnessSubject(db, name string) string {
	return dbSubject(db) + "|witness:" + api.SubjectEscape(name)
}

// graceFor is how old a checkpoint must be before the lack of cosignatures is an alert: the witnesses are given time to answer.
func (s *Service) graceFor() time.Duration {
	g := 3 * s.cfg.Interval
	if g < 10*time.Minute {
		g = 10 * time.Minute
	}
	return g
}

// Wanted computes the alerts that should be open (design 5.1 and 7). It is a function of the state, so the same state always gives the same
// alerts, a restart or a leader change changes nothing, and an alert is raised, changed or cleared only when this set differs from the open ones.
func (s *Service) wanted(ctx context.Context) ([]wanted, error) {
	rows, err := s.cfg.Store.Witnesses(ctx)
	if err != nil {
		return nil, err
	}
	set, err := s.cfg.Store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	states, err := s.cfg.Store.States(ctx)
	if err != nil {
		return nil, err
	}
	works, err := s.aggregates(ctx)
	if err != nil {
		return nil, err
	}
	dbOf := map[int64]string{}
	for _, w := range works {
		dbOf[w.log.ID] = w.log.Database
	}
	var out []wanted
	if logs, lerr := s.cfg.Pub.Logs(ctx); lerr == nil {
		for _, l := range logs {
			if ledgerround.Frozen(l) && s.now().Sub(l.UpdatedAt) > FrozenAlertAfter {
				out = append(out, wanted{AlertEpochStartFrozen, dbSubject(l.Database), "warning",
					fmt.Sprintf("The start of a new epoch of the aggregate log of database %s began %s ago and has not finished: the log is frozen and nothing new is published for it, and the witnesses are not asked about it. "+
						"To finish it, repeat the start (POST /databases/%s/ledger/aggregate-epoch) with the same head once the successor is declared at enough witnesses; to resend the closing statement to witnesses that are behind, POST /databases/%s/ledger/aggregate-epoch/resend; "+
						"to give up, POST /databases/%s/ledger/aggregate-epoch/abandon, which is allowed only while no witness recorded the statement.", l.Database, s.now().Sub(l.UpdatedAt).Round(time.Minute), l.Database, l.Database, l.Database)})
			}
		}
	}
	byID := map[int64]Row{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	// a witness that refused a checkpoint: the log that is published here is not the history the witness holds
	for _, st := range states {
		r, ok := byID[st.WitnessID]
		db, known := dbOf[st.LogID]
		if !ok || !r.Enabled || !st.Refused || !known {
			continue
		}
		out = append(out, wanted{AlertRefused, witnessSubject(db, r.Name), "critical",
			fmt.Sprintf("The witness %s refused the checkpoint of the aggregate log of database %s: %s This is what a rollback, a restored backup or a fork of the log looks like to a witness. "+
				"The witness keeps the checkpoint it cosigned; an auditor who requires its cosignature will not accept a history that does not extend it. "+
				"After a restore of the system database that you accepted: read the new origin (GET /databases/"+db+"/ledger/aggregate-epoch), declare it as a successor of the log in the configuration of every witness, then start the new epoch (POST the same path). The history above what the witnesses cosigned is declared lost.", r.Name, db, st.Refusal)})
	}
	if set.Threshold > 0 {
		pol, perr := policyOf(rows, set)
		if perr == nil {
			_, perr = pol.Validate()
		}
		if perr != nil {
			s.log.Warn("the witness policy is not valid; the alerts about the threshold are not evaluated", "error", perr.Error())
			return out, nil
		}
		now := s.now()
		for _, w := range works {
			cs, err := s.cfg.Store.Cosignatures(ctx, w.log.ID, w.cp.Size)
			if err != nil {
				return nil, err
			}
			var lines []witness.Cosignature
			for _, c := range cs {
				lines = append(lines, witness.Cosignature{Name: c.Name, ID: c.KeyID, Time: c.Time, Sig: c.Sig})
			}
			note, err := witness.Attach(w.cp.Note, lines)
			if err != nil {
				note = w.cp.Note
			}
			o, err := pol.EvaluateNote(note, now, true)
			if err != nil {
				return nil, err
			}
			age := now.Sub(w.cp.SignedAt)
			if o.Counted < set.Threshold && age > s.graceFor() {
				out = append(out, wanted{AlertBelowThreshold, dbSubject(w.log.Database), "warning",
					fmt.Sprintf("The newest checkpoint of the aggregate log of database %s (size %d, %s old) has %d of the %d cosignatures that the witness policy needs. "+
						"An auditor who requires them will refuse it.", w.log.Database, w.cp.Size, age.Round(time.Minute), o.Counted, set.Threshold)})
			}
			maxAge := time.Duration(set.MaxAgeSeconds) * time.Second
			if o.Newest > 0 && now.Sub(time.Unix(o.Newest, 0)) > maxAge*4/5 {
				out = append(out, wanted{AlertStale, dbSubject(w.log.Database), "warning",
					fmt.Sprintf("The newest cosignature of the aggregate log of database %s is %s old, at 80 percent of the maximum age of %s that the policy allows. "+
						"After that an auditor refuses it as stale.", w.log.Database, now.Sub(time.Unix(o.Newest, 0)).Round(time.Minute), maxAge)})
			}
		}
	}
	return out, nil
}

// reconcileAlerts makes the open alerts of the kinds of this package equal to the wanted ones.
func (s *Service) reconcileAlerts(ctx context.Context) error {
	if s.cfg.Alert == nil || s.cfg.OpenAlerts == nil {
		return nil
	}
	want, err := s.wanted(ctx)
	if err != nil {
		return err
	}
	open, err := s.cfg.OpenAlerts(ctx)
	if err != nil {
		return err
	}
	have := map[[2]string]string{}
	for _, o := range open {
		have[[2]string{o.Kind, o.Subject}] = o.Severity
	}
	wantSet := map[[2]string]bool{}
	cctx := context.WithoutCancel(ctx)
	for _, w := range want {
		k := [2]string{w.Kind, w.Subject}
		wantSet[k] = true
		if sev, ok := have[k]; !ok || sev != w.Severity {
			s.cfg.Alert(cctx, w.Kind, w.Severity, w.Subject, w.Message, true)
		}
	}
	for _, o := range open {
		if !wantSet[[2]string{o.Kind, o.Subject}] {
			s.cfg.Alert(cctx, o.Kind, o.Severity, o.Subject, "", false)
		}
	}
	return nil
}
