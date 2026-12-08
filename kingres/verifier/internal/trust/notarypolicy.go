// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package trust

import (
	"encoding/base64"
	"fmt"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/jsonx"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
	"github.com/KingresDB/Kingres/kingres/verifier/notaryproof"
)

// The notary policy of a trust file (design phase8-multinode-ledger.md 5.2, 15 and 18; ADR 0033). It is the member "notary_policy",
// optional, and it is the auditor's own statement of which notary network to believe: the chain id and the validator set that the auditor
// pins, when it was pinned and how long that pin is trusted, and how old a notary proof may be.
//
//	"notary_policy": {
//	  "chain_id": "kingres-notary",
//	  "validators": [ {"pub_key": "<base64 Ed25519 key>", "power": 10, "name": "validator0"}, ... ],
//	  "pinned_at": "2026-11-28T12:00:00Z",   (when the auditor obtained the set from a channel they trust)
//	  "trust_period": "720h",                 (a pinned set older than this is not trusted until it is refreshed)
//	  "max_notary_age": "24h",                (a notary block older than this fails a current-state check)
//	  "operator": "who runs the validators",  (optional text)
//	  "independent_of_log_operator": false    (the auditor's statement; false is printed as "no independent validator")
//	}
//
// A proof signed by another validator set is refused, with the instruction to refresh the pinned set from another channel (the long-range
// rule): the verifier never accepts a new set from the proof itself. A verifier older than this member refuses the file (it has no such
// member), which fails closed.

const (
	maxNotaryTrustPeriod = 8760 * time.Hour
	maxNotaryAge         = 8760 * time.Hour
)

// NotaryPolicy is a parsed notary policy.
type NotaryPolicy struct {
	ChainID     string
	Validators  []notaryproof.Validator
	Names       []string
	PinnedAt    time.Time
	TrustPeriod time.Duration
	MaxAge      time.Duration
	Operator    string
	Independent bool
}

// Pin is the policy as the pin of package notaryproof.
func (p *NotaryPolicy) Pin() notaryproof.Pin {
	return notaryproof.Pin{ChainID: p.ChainID, Validators: p.Validators, PinnedAt: p.PinnedAt, TrustPeriod: p.TrustPeriod}
}

func parseNotaryPolicy(v jsonx.Value) (*NotaryPolicy, error) {
	o, err := v.Object()
	if err != nil {
		return nil, err
	}
	if err := o.OnlyKeys("chain_id", "validators", "pinned_at", "trust_period", "max_notary_age", "operator", "independent_of_log_operator"); err != nil {
		return nil, err
	}
	p := &NotaryPolicy{}
	if p.ChainID, err = o.String("chain_id"); err != nil {
		return nil, err
	}
	if err := validLabel(p.ChainID); err != nil {
		return nil, fmt.Errorf("%s.chain_id: %w", o.Path(), err)
	}
	vs, err := o.Array("validators")
	if err != nil {
		return nil, err
	}
	if len(vs) == 0 || len(vs) > notaryproof.MaxValidators {
		return nil, fmt.Errorf("%s.validators has %d entries, expected 1 to %d", o.Path(), len(vs), notaryproof.MaxValidators)
	}
	seen := map[string]bool{}
	var total int64
	for _, vv := range vs {
		vo, err := vv.Object()
		if err != nil {
			return nil, err
		}
		if err := vo.OnlyKeys("pub_key", "power", "name"); err != nil {
			return nil, err
		}
		ks, err := vo.String("pub_key")
		if err != nil {
			return nil, err
		}
		kb, err := signednote.DecodeBase64(ks)
		if err != nil || len(kb) != 32 {
			return nil, fmt.Errorf("%s.pub_key is not 32 bytes of canonical base64 (an Ed25519 key)", vo.Path())
		}
		if err := notaryproof.CheckValidatorKey(kb); err != nil {
			return nil, fmt.Errorf("%s.pub_key cannot be used: %w", vo.Path(), err)
		}
		if seen[string(kb)] {
			return nil, fmt.Errorf("%s: a validator key appears twice", vo.Path())
		}
		seen[string(kb)] = true
		pw, err := vo.Int64("power", 1, 1<<50)
		if err != nil {
			return nil, err
		}
		if total += pw; total > 1<<58 {
			return nil, fmt.Errorf("%s: the total voting power is too large", o.Path())
		}
		name := ""
		if vo.Has("name") {
			if name, err = vo.String("name"); err != nil {
				return nil, err
			}
			if err := validLabel(name); err != nil {
				return nil, fmt.Errorf("%s.name: %w", vo.Path(), err)
			}
		}
		p.Validators = append(p.Validators, notaryproof.Validator{PubKey: kb, Power: pw})
		p.Names = append(p.Names, name)
	}
	pa, err := o.String("pinned_at")
	if err != nil {
		return nil, err
	}
	if p.PinnedAt, err = time.Parse(time.RFC3339, pa); err != nil {
		return nil, fmt.Errorf("%s.pinned_at %q is not an RFC 3339 time", o.Path(), pa)
	}
	p.PinnedAt = p.PinnedAt.UTC()
	if p.TrustPeriod, err = durationMember(o, "trust_period", true); err != nil {
		return nil, err
	}
	if p.TrustPeriod > maxNotaryTrustPeriod {
		return nil, fmt.Errorf("%s.trust_period is %s, expected at most %s", o.Path(), p.TrustPeriod, maxNotaryTrustPeriod)
	}
	if p.MaxAge, err = durationMember(o, "max_notary_age", true); err != nil {
		return nil, err
	}
	if p.MaxAge > maxNotaryAge {
		return nil, fmt.Errorf("%s.max_notary_age is %s, expected at most %s", o.Path(), p.MaxAge, maxNotaryAge)
	}
	if o.Has("operator") {
		if p.Operator, err = o.String("operator"); err != nil {
			return nil, err
		}
		if err := validLabel(p.Operator); err != nil {
			return nil, fmt.Errorf("%s.operator: %w", o.Path(), err)
		}
	}
	if o.Has("independent_of_log_operator") {
		f, err := o.Field("independent_of_log_operator")
		if err != nil {
			return nil, err
		}
		if p.Independent, err = f.Bool(); err != nil {
			return nil, err
		}
	}
	return p, nil
}

type notaryValidatorJSON struct {
	PubKey string `json:"pub_key"`
	Power  int64  `json:"power"`
	Name   string `json:"name,omitempty"`
}

type notaryPolicyJSON struct {
	ChainID     string                `json:"chain_id"`
	Validators  []notaryValidatorJSON `json:"validators"`
	PinnedAt    string                `json:"pinned_at"`
	TrustPeriod string                `json:"trust_period"`
	MaxAge      string                `json:"max_notary_age"`
	Operator    string                `json:"operator,omitempty"`
	Independent bool                  `json:"independent_of_log_operator"`
}

func (p *NotaryPolicy) json() *notaryPolicyJSON {
	if p == nil {
		return nil
	}
	j := &notaryPolicyJSON{ChainID: p.ChainID, Validators: []notaryValidatorJSON{}, PinnedAt: p.PinnedAt.UTC().Format(time.RFC3339), TrustPeriod: p.TrustPeriod.String(),
		MaxAge: p.MaxAge.String(), Operator: p.Operator, Independent: p.Independent}
	for i, v := range p.Validators {
		j.Validators = append(j.Validators, notaryValidatorJSON{PubKey: encB64(v.PubKey), Power: v.Power, Name: p.Names[i]})
	}
	return j
}

func encB64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
