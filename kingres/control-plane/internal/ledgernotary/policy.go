// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgernotary

import (
	"context"
	"encoding/base64"
	"errors"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ledgerpub"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

// The notary policy of the trust file as a download (design phase8-multinode-ledger.md 26, choice I-8). It is the member "notary_policy" that
// kingres-verify reads (verifier/internal/trust/notarypolicy.go). The member is the operator's statement, like the witness policy of choice I-1:
// the validator set in it is the one the stored registration proofs name, so a file made this way pins what this cluster's notary says about itself.
// An auditor who needs protection from the operator takes the validator set from a channel of his own, never from this file; the note of the
// operation says so.
const (
	// DefaultTrustPeriod is how long a pinned validator set is trusted before it must be refreshed (the example of the verifier README).
	DefaultTrustPeriod = 720 * time.Hour
	// DefaultMaxNotaryAge is how old the block of a proof may be for a check of the current state.
	DefaultMaxNotaryAge = 24 * time.Hour
)

// Policy returns the value of the member "notary_policy" for a trust file: the chain id and the validator set of the newest stored registration proof
// of an active aggregate log, pinned at the time of the call, with the default trust period and maximum age and no claim of independence. The proofs of
// all active aggregate logs must name the same chain and the same set; a disagreement is refused (a file that pins one of two sets would be wrong for
// the logs of the other). It reads the system database only, so any server can answer, and it asks the notary nothing.
func (s *Service) Policy(ctx context.Context) (map[string]any, error) {
	logs, err := s.cfg.Pub.Logs(ctx)
	if err != nil {
		return nil, err
	}
	var best *notaryproof.Proof
	var bestAt time.Time
	for _, l := range logs {
		if l.Kind != ledgerpub.KindAggregate || l.State != ledgerpub.StateActive {
			continue
		}
		sp, err := s.cfg.Store.Proof(ctx, l.ID)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		p, err := notaryproof.Parse(sp.Data)
		if err != nil {
			continue // a stored proof that cannot be read names no set; the others decide
		}
		if err := checkSet(p); err != nil {
			continue
		}
		if best != nil && !sameSet(best, p) {
			return nil, problem.New(problem.Conflict, "The stored registration proofs name different validator sets or chains, so no single notary policy can be made from them; wait for the notary to be asked again or look at the Notary tab.")
		}
		if best == nil || sp.StoredAt.After(bestAt) {
			best, bestAt = p, sp.StoredAt
		}
	}
	if best == nil {
		return nil, problem.New(problem.Conflict, "No registration proof of the notary is stored yet, so there is no validator set to put into a trust file. Switch the notary on and wait until the Notary tab shows a proof for a log.")
	}
	vs := make([]any, 0, len(best.Validators))
	for _, v := range best.Validators {
		vs = append(vs, map[string]any{"pub_key": base64.StdEncoding.EncodeToString(v.PubKey), "power": v.Power})
	}
	return map[string]any{
		"chain_id":                    best.ChainID,
		"validators":                  vs,
		"pinned_at":                   s.now().Format(time.RFC3339),
		"trust_period":                DefaultTrustPeriod.String(),
		"max_notary_age":              DefaultMaxNotaryAge.String(),
		"independent_of_log_operator": false,
	}, nil
}

// checkSet says whether a proof names a validator set the verifier would accept as a pin.
func checkSet(p *notaryproof.Proof) error {
	if p.ChainID == "" || len(p.Validators) == 0 || len(p.Validators) > notaryproof.MaxValidators {
		return errors.New("no usable validator set")
	}
	seen := map[string]bool{}
	var total int64
	for _, v := range p.Validators {
		if len(v.PubKey) != 32 || v.Power < 1 || v.Power > 1<<50 || seen[string(v.PubKey)] {
			return errors.New("validator not usable")
		}
		if err := notaryproof.CheckValidatorKey(v.PubKey); err != nil {
			return err
		}
		seen[string(v.PubKey)] = true
		if total += v.Power; total > 1<<58 {
			return errors.New("voting power too large")
		}
	}
	return nil
}

func sameSet(a, b *notaryproof.Proof) bool {
	if a.ChainID != b.ChainID || len(a.Validators) != len(b.Validators) {
		return false
	}
	m := map[string]int64{}
	for _, v := range a.Validators {
		m[string(v.PubKey)] = v.Power
	}
	for _, v := range b.Validators {
		if p, ok := m[string(v.PubKey)]; !ok || p != v.Power {
			return false
		}
	}
	return true
}
