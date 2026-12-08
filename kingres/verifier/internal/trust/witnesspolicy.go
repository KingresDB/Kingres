// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package trust

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/jsonx"
	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// The witness policy of a trust file (design phase8-multinode-ledger.md 3.3, 5.1 and 18; ADR 0033). It is the member "witness_policy" of
// the file, optional, and it is the auditor's own statement: which witnesses, how many of them must have cosigned a checkpoint, and how
// old a cosignature may be.
//
//	"witness_policy": {
//	  "witnesses": [ {"name": "w1.example", "key": "<name>+<hex id>+<base64 of 0x04 and the key>",
//	                  "operator": "who runs it", "independent_of_log_operator": false}, ... ],
//	  "threshold": 3,
//	  "max_cosignature_age": "24h",          (a duration, or a number of seconds; required)
//	  "max_cosignature_skew": "5m",          (optional, default 5 minutes)
//	  "assumed_colluding": 1                 (optional, the f of 2k - n > f)
//	}
//
// A verifier older than this member refuses the whole file (it has no such member), which fails closed: it cannot be made to ignore a
// policy by being older. The old reserved member "witnesses" stays and must stay empty.

// MaxWitnessAge and MaxSkewLimit bound the durations of the policy.
const maxSkewLimit = 24 * time.Hour

// WitnessPolicy is a parsed witness policy.
type WitnessPolicy struct {
	witness.Policy
	// Warnings are what Validate said (a threshold below the recommended one).
	Warnings []string
}

func parseWitnessPolicy(v jsonx.Value) (*WitnessPolicy, error) {
	o, err := v.Object()
	if err != nil {
		return nil, err
	}
	if err := o.OnlyKeys("witnesses", "threshold", "max_cosignature_age", "max_cosignature_skew", "assumed_colluding"); err != nil {
		return nil, err
	}
	ws, err := o.Array("witnesses")
	if err != nil {
		return nil, err
	}
	if len(ws) > witness.MaxWitnesses {
		return nil, fmt.Errorf("%s.witnesses has %d entries, expected at most %d", o.Path(), len(ws), witness.MaxWitnesses)
	}
	p := &WitnessPolicy{}
	for _, wv := range ws {
		wo, err := wv.Object()
		if err != nil {
			return nil, err
		}
		if err := wo.OnlyKeys("name", "key", "operator", "independent_of_log_operator"); err != nil {
			return nil, err
		}
		name, err := wo.String("name")
		if err != nil {
			return nil, err
		}
		vkey, err := wo.String("key")
		if err != nil {
			return nil, err
		}
		c, err := witness.ParseVKey(vkey)
		if err != nil {
			return nil, fmt.Errorf("%s.key: %w", wo.Path(), err)
		}
		if c.Name != name {
			return nil, fmt.Errorf("%s: name is %q but the name in key is %q (the signature lines carry the name of the key)", wo.Path(), name, c.Name)
		}
		if wo.Has("operator") {
			if c.Operator, err = wo.String("operator"); err != nil {
				return nil, err
			}
			if err := validLabel(c.Operator); err != nil {
				return nil, fmt.Errorf("%s.operator: %w", wo.Path(), err)
			}
		}
		if wo.Has("independent_of_log_operator") {
			f, err := wo.Field("independent_of_log_operator")
			if err != nil {
				return nil, err
			}
			if c.Independent, err = f.Bool(); err != nil {
				return nil, err
			}
		}
		p.Witnesses = append(p.Witnesses, c)
	}
	k, err := o.Int64("threshold", 1, int64(witness.MaxWitnesses))
	if err != nil {
		return nil, err
	}
	p.Threshold = int(k)
	if p.MaxAge, err = durationMember(o, "max_cosignature_age", true); err != nil {
		return nil, err
	}
	if p.MaxSkew, err = durationMember(o, "max_cosignature_skew", false); err != nil {
		return nil, err
	}
	if p.MaxSkew > maxSkewLimit {
		return nil, fmt.Errorf("%s.max_cosignature_skew is %s, expected at most %s", o.Path(), p.MaxSkew, maxSkewLimit)
	}
	if o.Has("assumed_colluding") {
		f, err := o.Int64("assumed_colluding", 0, int64(witness.MaxWitnesses))
		if err != nil {
			return nil, err
		}
		p.AssumedColluding = int(f)
	}
	if p.Warnings, err = p.Policy.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", o.Path(), err)
	}
	return p, nil
}

// durationMember reads a member that is a number of seconds or a Go duration text ("24h", "90m").
func durationMember(o jsonx.Object, name string, required bool) (time.Duration, error) {
	if !o.Has(name) {
		if required {
			return 0, fmt.Errorf("%s.%s is required with a witness policy", o.Path(), name)
		}
		return 0, nil
	}
	v, err := o.Field(name)
	if err != nil {
		return 0, err
	}
	var d time.Duration
	switch v.Kind() {
	case jsonx.KindString:
		s, _ := v.String()
		if d, err = time.ParseDuration(s); err != nil || strings.TrimSpace(s) != s {
			return 0, fmt.Errorf("%s: %q is not a duration such as 24h or 90m", v.Path(), s)
		}
	default:
		n, err := v.Int64(1, int64(witness.MaxAgeLimit/time.Second))
		if err != nil {
			return 0, err
		}
		d = time.Duration(n) * time.Second
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be positive", v.Path())
	}
	return d, nil
}

type witnessJSON struct {
	Name        string `json:"name"`
	Key         string `json:"key"`
	Operator    string `json:"operator,omitempty"`
	Independent bool   `json:"independent_of_log_operator"`
}

type witnessPolicyJSON struct {
	Witnesses        []witnessJSON `json:"witnesses"`
	Threshold        int           `json:"threshold"`
	MaxAge           string        `json:"max_cosignature_age"`
	MaxSkew          string        `json:"max_cosignature_skew,omitempty"`
	AssumedColluding int           `json:"assumed_colluding,omitempty"`
}

func (p *WitnessPolicy) json() *witnessPolicyJSON {
	if p == nil {
		return nil
	}
	j := &witnessPolicyJSON{Witnesses: []witnessJSON{}, Threshold: p.Threshold, MaxAge: p.MaxAge.String(), AssumedColluding: p.AssumedColluding}
	if p.MaxSkew > 0 {
		j.MaxSkew = p.MaxSkew.String()
	}
	for _, w := range p.Witnesses {
		j.Witnesses = append(j.Witnesses, witnessJSON{Name: w.Name, Key: w.VKey(), Operator: w.Operator, Independent: w.Independent})
	}
	return j
}

// NewWitnessPolicy checks a policy built by a caller (a test, a tool) and wraps it.
func NewWitnessPolicy(p witness.Policy) (*WitnessPolicy, error) {
	w, err := p.Validate()
	if err != nil {
		return nil, err
	}
	return &WitnessPolicy{Policy: p, Warnings: w}, nil
}

var errNoPolicy = errors.New("the trust file has no witness_policy")

// RequirePolicy returns the policy or an error that says the trust file has none.
func (f *File) RequirePolicy() (*WitnessPolicy, error) {
	if f.Witness == nil {
		return nil, errNoPolicy
	}
	return f.Witness, nil
}
