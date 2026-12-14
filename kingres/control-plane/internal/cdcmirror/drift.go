// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmirror

// The drift check (design section 6, "The drift check", trial X14) compares a random key range of the target with the source, but only when the range was quiet. The rule
// is pure: the keeper reads the positions and the per-range counters of the applier and asks Accept.

// DriftRound is what the keeper knows after reading one range on both sides.
type DriftRound struct {
	// CoveredAtStart is true when the mirror's committed position covered the source's position read just before the range was read.
	CoveredAtStart bool
	// SourceAdvanced is true when the source's position read just after the range was read is beyond what the mirror had committed when the round started and a transaction in
	// between touched the range (the applier counts transactions per table by key range).
	TouchedRange bool
	// Applied is true when the mirror applied any transaction of the table between the two reads.
	AppliedBetween bool
	// SourceMoved is true when the source's second position is beyond the mirror's committed position at the end (the source wrote something that has not arrived yet).
	SourceMovedPastCommitted bool
}

// Verdict is the result of a round.
type Verdict int

// The verdicts.
const (
	// Compare: the range was quiet; the digests are compared and a difference is mirrorDiverged.
	Compare Verdict = iota
	// Inconclusive: the range may have changed during the read; it is skipped (three skips are logged).
	Inconclusive
)

// Accept decides whether a round may be compared. A range is accepted only when the mirror covered the source's position at the start, no transaction touched the range in
// between and the source did not move past what the mirror had committed (a write to the range that has not arrived would look like a difference).
func (r DriftRound) Accept() Verdict {
	if !r.CoveredAtStart || r.TouchedRange || r.SourceMovedPastCommitted {
		return Inconclusive
	}
	// a transaction applied between the reads that did not touch the range is harmless
	return Compare
}

// SkipsBeforeLog is the number of inconclusive rounds of one table in a row after which the skips are logged.
const SkipsBeforeLog = 3

// SkipCounter counts consecutive inconclusive rounds of a table.
type SkipCounter struct{ n int }

// Record adds a verdict and reports whether the skips must now be logged (every SkipsBeforeLog-th in a row).
func (c *SkipCounter) Record(v Verdict) (log bool) {
	if v == Compare {
		c.n = 0
		return false
	}
	c.n++
	return c.n%SkipsBeforeLog == 0
}
