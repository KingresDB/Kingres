// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package witness

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/signednote"
)

// Limits of a policy.
const (
	// MaxWitnesses is the most witnesses a policy lists. A note holds at most signednote.MaxSignatures lines and one is the log's own.
	MaxWitnesses = signednote.MaxSignatures - 4
	// MaxAgeLimit is the longest max_cosignature_age: a policy that accepts a cosignature a year old accepts a stale history.
	MaxAgeLimit = 366 * 24 * time.Hour
	// FutureSkew is how far in the future a cosignature time may be (a clock that runs ahead); a later one counts for nothing
	// (tlog-cosignature: "verifiers MAY reject checkpoint cosignatures with timestamps in the future").
	FutureSkew = 10 * time.Minute
)

// Policy is the witness policy of an auditor (design 3.3 and 5.1, ADR 0033): which witnesses, how many of them must have cosigned a
// checkpoint, and how old a cosignature may be.
//
// The rule for the number: with n witnesses and a threshold k, an operator can show fork A to one set of k witnesses and fork B to
// another; two such sets share at least 2k - n witnesses, and an honest one of them refuses the second fork. A split view therefore needs
// at least 2k - n colluding witnesses. A policy is refused when 2k <= n (two disjoint quorums exist), and when AssumedColluding is set
// (f, at least 1) it is refused unless 2k - n > f. k of at least floor(2n/3) + 1 is recommended and a lower one is a warning.
type Policy struct {
	Witnesses []Cosigner
	Threshold int
	// MaxAge is max_cosignature_age: a cosignature older than this at the reference time does not count (current state checks).
	MaxAge time.Duration
	// AssumedColluding is f, the number of colluding witnesses the auditor assumes; 0 means that only the structural rule 2k > n is
	// applied.
	AssumedColluding int
	// MaxSkew is max_cosignature_skew: counted cosignature times that differ by more than this are a warning (a witness with a
	// wrong clock cannot be told apart otherwise). Zero means DefaultMaxSkew.
	MaxSkew time.Duration
}

// DefaultMaxSkew is the default max_cosignature_skew.
const DefaultMaxSkew = 5 * time.Minute

// Validate checks the policy and returns its warnings.
func (p Policy) Validate() (warnings []string, err error) {
	n, k := len(p.Witnesses), p.Threshold
	if n < 1 {
		return nil, errors.New("a witness policy lists at least one witness")
	}
	if n > MaxWitnesses {
		return nil, fmt.Errorf("a witness policy lists %d witnesses, expected at most %d", n, MaxWitnesses)
	}
	names := map[string]bool{}
	keys := map[string]bool{}
	for _, w := range p.Witnesses {
		if _, err := NewCosigner(w.Name, w.Public); err != nil {
			return nil, err
		}
		if names[w.Name] {
			return nil, fmt.Errorf("witness %q is listed twice", w.Name)
		}
		names[w.Name] = true
		// the signed message does not commit to the name: one key under two names would be one witness counted twice
		if keys[string(w.Public)] {
			return nil, fmt.Errorf("witness %q has the same key as another witness: a key is one witness, however many names it has", w.Name)
		}
		keys[string(w.Public)] = true
	}
	if k < 1 || k > n {
		return nil, fmt.Errorf("the threshold is %d, expected 1 to %d (the number of witnesses)", k, n)
	}
	if 2*k <= n {
		return nil, fmt.Errorf("the threshold %d of %d witnesses is refused: with k <= n/2 two disjoint sets of %d witnesses can each cosign another history and nobody sees both; k must be more than half", k, n, k)
	}
	if p.AssumedColluding < 0 {
		return nil, errors.New("the number of colluding witnesses assumed is not negative")
	}
	if f := p.AssumedColluding; f > 0 && 2*k-n <= f {
		return nil, fmt.Errorf("the threshold %d of %d witnesses does not hold against %d colluding witnesses: a split view needs only %d (2k - n), and the policy needs 2k - n > %d", k, n, f, 2*k-n, f)
	}
	if p.MaxAge <= 0 {
		return nil, errors.New("max_cosignature_age is required and must be positive")
	}
	if p.MaxAge > MaxAgeLimit {
		return nil, fmt.Errorf("max_cosignature_age is %s, expected at most %s", p.MaxAge, MaxAgeLimit)
	}
	if rec := 2*n/3 + 1; k < rec {
		warnings = append(warnings, fmt.Sprintf("the threshold %d of %d witnesses is below the recommended %d (floor(2n/3) + 1): a split view needs only %d colluding witnesses", k, n, rec, 2*k-n))
	}
	return warnings, nil
}

// Tolerance is the number of colluding witnesses under which no split view is possible: 2k - n - 1.
func (p Policy) Tolerance() int { return 2*p.Threshold - len(p.Witnesses) - 1 }

// Counted is a valid cosignature and how it was judged.
type Counted struct {
	Name string
	Time int64
	// Stale: older than MaxAge at the reference time. Future: later than the reference time by more than FutureSkew.
	Stale, Future bool
}

// Outcome is the result of Evaluate.
type Outcome struct {
	// Cosignatures are the valid cosignatures of the policy's witnesses, one for each witness, by name.
	Cosignatures []Counted
	// Counted is how many of them count (neither stale nor from the future); Threshold is what the policy needs.
	Counted, Threshold int
	// Newest is the time of the newest valid cosignature (0 when there is none), Oldest of the oldest counted one.
	Newest int64
	// Wrong names the witnesses whose line did not verify; Missing the witnesses that have no valid cosignature.
	Wrong, Missing []string
	// AgeChecked says whether the age was part of the judgement (false for "as of the time of the cosignatures").
	AgeChecked bool
	// Met: Counted >= Threshold.
	Met bool
	// Independent is how many counted witnesses the auditor marked independent of the log operator; ListedIndependent how many
	// witnesses of the policy are marked so. With none counted independent the output must say "no independent witness".
	Independent, ListedIndependent int
	// SkewWarning is set when the times of the counted cosignatures differ by more than the maximum skew; Spread is the difference.
	SkewWarning bool
	Spread      time.Duration
	// LaterThanRef: a valid cosignature is dated after the reference time, which an "as of" check must fail.
	LaterThanRef bool
}

// Reason says in a sentence why a policy is not met (empty when it is).
func (o Outcome) Reason() string {
	if o.Met {
		return ""
	}
	stale, future := 0, 0
	for _, c := range o.Cosignatures {
		if c.Stale {
			stale++
		}
		if c.Future {
			future++
		}
	}
	s := fmt.Sprintf("%d of the %d cosignatures that the policy needs count", o.Counted, o.Threshold)
	if len(o.Cosignatures) == 0 {
		s += ", and the checkpoint carries no valid cosignature of a listed witness (stripped, or never cosigned)"
	}
	if stale > 0 {
		s += fmt.Sprintf("; %d older than the maximum age", stale)
	}
	if future > 0 {
		s += fmt.Sprintf("; %d dated in the future", future)
	}
	if len(o.Wrong) > 0 {
		s += fmt.Sprintf("; %d line(s) of listed witnesses do not verify (%v)", len(o.Wrong), o.Wrong)
	}
	return s
}

// Evaluate judges the cosignatures of a checkpoint against the policy at the reference time ref.
//
// For a check of the current state ref is now and checkAge is true: a cosignature counts only when ref - MaxAge <= its time <= ref +
// FutureSkew. For an archive (design 5.1, "Age and archived bundles") ref is the time the auditor states with --as-of and the same rule
// applies at that time, so the result reads "agreed by k witnesses as of ref"; with checkAge false the age is not judged at all, only
// the future rule against ref, and the caller must say that freshness was not checked. n must be a note whose text has been verified
// against the log's key by the caller; the cosignatures are verified here over its text.
func (p Policy) Evaluate(n *signednote.Note, ref time.Time, checkAge bool) Outcome {
	tol := FutureSkew
	if !checkAge {
		tol = 0
	}
	return p.evaluate(n, ref, checkAge, tol)
}

// EvaluateAsOf judges the cosignatures as of a time the auditor states (--as-of): no cosignature may be dated after it (no tolerance), and
// with checkAge the age rule applies at that time. The result reads "agreed by k witnesses as of asOf".
func (p Policy) EvaluateAsOf(n *signednote.Note, asOf time.Time, checkAge bool) Outcome {
	return p.evaluate(n, asOf, checkAge, 0)
}

// Newest returns the time of the newest valid cosignature of the policy's witnesses (false when there is none).
func (p Policy) Newest(n *signednote.Note) (time.Time, bool) {
	valid, _ := Verify(n, p.Witnesses)
	var best int64
	for _, v := range valid {
		if v.Time > best {
			best = v.Time
		}
	}
	return time.Unix(best, 0), len(valid) > 0
}

func (p Policy) evaluate(n *signednote.Note, ref time.Time, checkAge bool, tol time.Duration) Outcome {
	valid, wrong := Verify(n, p.Witnesses)
	o := Outcome{Threshold: p.Threshold, Wrong: wrong, AgeChecked: checkAge}
	have := map[string]bool{}
	for _, v := range valid {
		c := Counted{Name: v.Cosigner.Name, Time: v.Time}
		t := time.Unix(v.Time, 0)
		if t.After(ref.Add(tol)) {
			c.Future = true
			o.LaterThanRef = true
		} else if checkAge && ref.Sub(t) > p.MaxAge {
			c.Stale = true
		}
		if !c.Stale && !c.Future {
			o.Counted++
			if v.Cosigner.Independent {
				o.Independent++
			}
		}
		if v.Time > o.Newest {
			o.Newest = v.Time
		}
		have[c.Name] = true
		o.Cosignatures = append(o.Cosignatures, c)
	}
	var lo, hi int64
	first := true
	for _, c := range o.Cosignatures {
		if c.Stale || c.Future {
			continue
		}
		if first || c.Time < lo {
			lo = c.Time
		}
		if first || c.Time > hi {
			hi = c.Time
		}
		first = false
	}
	maxSkew := p.MaxSkew
	if maxSkew <= 0 {
		maxSkew = DefaultMaxSkew
	}
	o.Spread = time.Duration(hi-lo) * time.Second
	o.SkewWarning = !first && o.Spread > maxSkew
	for _, w := range p.Witnesses {
		if w.Independent {
			o.ListedIndependent++
		}
		if !have[w.Name] {
			o.Missing = append(o.Missing, w.Name)
		}
	}
	sort.Slice(o.Cosignatures, func(i, j int) bool { return o.Cosignatures[i].Name < o.Cosignatures[j].Name })
	sort.Strings(o.Missing)
	sort.Strings(o.Wrong)
	o.Met = o.Counted >= p.Threshold
	return o
}

// SameText reports whether two notes carry the same checkpoint text (the identity of a checkpoint is its text, never its lines).
func SameText(a, b *signednote.Note) bool { return bytes.Equal(a.Text, b.Text) }
