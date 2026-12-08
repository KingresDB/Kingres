// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import "time"

// The schemas of the witnesses of the ledger (contract 0.51.0; design phase8-multinode-ledger.md, ADR 0033). A witness is public information: its
// verifier key is public and no secret is part of any of these types.

// LedgerWitness is a witness as the API shows it, with what the leader knows of it over the aggregate logs.
type LedgerWitness struct {
	ID                       int64   `json:"id"`
	Name                     string  `json:"name"`
	SubmissionURL            string  `json:"submissionUrl"`
	MonitorURL               *string `json:"monitorUrl"`
	VKey                     string  `json:"vkey"`
	Operator                 string  `json:"operator"`
	IndependentOfLogOperator bool    `json:"independentOfLogOperator"`
	Enabled                  bool    `json:"enabled"`
	// Status is never, ok, lagging, unreachable or refused.
	Status string `json:"status"`
	// LastCosignedSize is the largest size of an aggregate log that the witness cosigned (0 when none); LagSize is how far the newest checkpoint is above it.
	LastCosignedSize int64      `json:"lastCosignedSize"`
	LastCosignedAt   *time.Time `json:"lastCosignedAt"`
	LagSize          int64      `json:"lagSize"`
	LastError        *string    `json:"lastError"`
	// Refusal is what the witness said when it refused a checkpoint (a fork or a rollback); null when it did not.
	Refusal *string `json:"refusal"`
}

// LedgerWitnessSettings are the settings of the witness policy.
type LedgerWitnessSettings struct {
	// Threshold is k; 0 means no policy (the witnesses are still asked and no alert about the threshold is raised).
	Threshold                 int `json:"threshold"`
	MaxCosignatureAgeSeconds  int `json:"maxCosignatureAgeSeconds"`
	MaxCosignatureSkewSeconds int `json:"maxCosignatureSkewSeconds"`
	AssumedColluding          int `json:"assumedColluding"`
}

// LedgerWitnessSummary says what the list adds up to.
type LedgerWitnessSummary struct {
	Listed int `json:"listed"`
	// Enabled are the witnesses that are asked; Independent are the enabled ones that the operator stated are independent of the log operator.
	Enabled     int      `json:"enabled"`
	Independent int      `json:"independent"`
	PolicyValid bool     `json:"policyValid"`
	PolicyError *string  `json:"policyError"`
	Warnings    []string `json:"warnings"`
	// Statement is the sentence that the console shows next to the counts (what the witnesses prove and do not prove).
	Statement string `json:"statement"`
}

// LedgerWitnessList is the answer of listLedgerWitnesses.
type LedgerWitnessList struct {
	Items    []LedgerWitness       `json:"items"`
	Settings LedgerWitnessSettings `json:"settings"`
	Summary  LedgerWitnessSummary  `json:"summary"`
}

// LedgerWitnessCreate is the body of addLedgerWitness.
type LedgerWitnessCreate struct {
	Name                     string  `json:"name"`
	SubmissionURL            string  `json:"submissionUrl"`
	MonitorURL               *string `json:"monitorUrl"`
	VKey                     string  `json:"vkey"`
	Operator                 string  `json:"operator"`
	IndependentOfLogOperator bool    `json:"independentOfLogOperator"`
	Enabled                  bool    `json:"enabled"`
}

// LedgerWitnessUpdate is the body of updateLedgerWitness; a nil member is left as it is. The key cannot change (a new key is a new witness). An
// empty monitorUrl removes the monitoring URL.
type LedgerWitnessUpdate struct {
	Name                     *string `json:"name"`
	SubmissionURL            *string `json:"submissionUrl"`
	MonitorURL               *string `json:"monitorUrl"`
	Operator                 *string `json:"operator"`
	IndependentOfLogOperator *bool   `json:"independentOfLogOperator"`
	Enabled                  *bool   `json:"enabled"`
}

// LedgerWitnessSettingsUpdate is the body of updateLedgerWitnessSettings; a nil member is left as it is.
type LedgerWitnessSettingsUpdate struct {
	Threshold                 *int `json:"threshold"`
	MaxCosignatureAgeSeconds  *int `json:"maxCosignatureAgeSeconds"`
	MaxCosignatureSkewSeconds *int `json:"maxCosignatureSkewSeconds"`
	AssumedColluding          *int `json:"assumedColluding"`
}

// LedgerWitnessPolicy is the answer of getLedgerWitnessPolicy: the member of a trust file that an auditor who chooses to trust these witnesses adds
// (kingres-verify reads it as it is).
type LedgerWitnessPolicy struct {
	// WitnessPolicy is the value of the member "witness_policy" of the trust file.
	WitnessPolicy map[string]any `json:"witnessPolicy"`
	// Member is the member as text, ready to paste into the trust file: "witness_policy": {...}.
	Member   string   `json:"member"`
	Warnings []string `json:"warnings"`
	Note     string   `json:"note"`
}

// LedgerWitnessCosignature is a cosignature that a checkpoint of the aggregate carries.
type LedgerWitnessCosignature struct {
	Witness     string    `json:"witness"`
	Time        time.Time `json:"time"`
	Independent bool      `json:"independent"`
	// Valid is true when the cosignature verified now under the key of the witness over the text of the checkpoint (only those are stored).
	Valid bool `json:"valid"`
}

// LedgerAggregateWitnesses is what the cosignatures of an aggregate checkpoint add up to under the settings.
type LedgerAggregateWitnesses struct {
	Listed      int `json:"listed"`
	Cosigned    int `json:"cosigned"`
	Counted     int `json:"counted"`
	Threshold   int `json:"threshold"`
	Independent int `json:"independent"`
	// Newest is the time of the newest cosignature; null when there is none.
	Newest *time.Time `json:"newest"`
}

// LedgerAggregateEpoch is the answer of getLedgerAggregateEpoch: the origins of the aggregate log of a database now and in the next epoch, which an
// operator declares at every witness before a new epoch is started (contract 0.51.0).
type LedgerAggregateEpoch struct {
	Database   string `json:"database"`
	Epoch      int    `json:"epoch"`
	Origin     string `json:"origin"`
	NextEpoch  int    `json:"nextEpoch"`
	NextOrigin string `json:"nextOrigin"`
	// Witnessed is true when at least one witness is enabled: only then a new epoch is needed and possible.
	Witnessed bool `json:"witnessed"`
	// Waiting is true when a start closed the old log and has not created the new one (repeat the start).
	Waiting bool `json:"waiting"`
	// ClosingSize and ClosingRoot are what the closing statement named (null before a start closed the log).
	ClosingSize *int64  `json:"closingSize"`
	ClosingRoot *string `json:"closingRoot"`
	// Frozen is true while a start of a new epoch holds the open log at FrozenHead ("<size>:<root in hex>", null when not frozen).
	Frozen     bool    `json:"frozen"`
	FrozenHead *string `json:"frozenHead"`
}

// LedgerAggregateEpochRequest is the body of startLedgerAggregateEpoch.
type LedgerAggregateEpochRequest struct {
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Confirm string `json:"confirm"`
	// ConfirmHead is "<size>:<root in hex>" of the head the operator expects to close: required when the witness policy has no threshold, checked whenever given.
	ConfirmHead string `json:"confirmHead,omitempty"`
}

// LedgerAggregateEpochAbandonRequest is the body of abandonLedgerAggregateEpochStart.
type LedgerAggregateEpochAbandonRequest struct {
	Reason  string `json:"reason"`
	Confirm string `json:"confirm"`
}

// LedgerAggregateEpochResult is the answer of startLedgerAggregateEpoch.
type LedgerAggregateEpochResult struct {
	LedgerAggregateEpoch
	// Accepted are the witnesses that recorded the closing statement; Behind the others (another head, no answer, a refusal): they stay on the old log.
	Accepted []string `json:"accepted"`
	Behind   []string `json:"behind"`
	// Resent are the witnesses that recorded the same closing statement in a repeat of the start (the successor had no checkpoint yet).
	Resent []string `json:"resent"`
}
