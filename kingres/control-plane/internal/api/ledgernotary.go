// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import "time"

// The schemas of the notary of the ledger (contract 0.51.0; design phase8-multinode-ledger.md 5.2, 23 and 26). Nothing here is secret: the validator
// address is public and the keys of the notary node stay in its home directory.

// LedgerNotarySettings is the switch of the submitter.
type LedgerNotarySettings struct {
	Enabled bool `json:"enabled"`
}

// LedgerNotarySettingsUpdate is the body of updateLedgerNotarySettings.
type LedgerNotarySettingsUpdate struct {
	Enabled *bool `json:"enabled"`
}

// LedgerNotaryNode is the status of the notary node that the leader asked.
type LedgerNotaryNode struct {
	ChainID          string `json:"chainId"`
	Height           int64  `json:"height"`
	CatchingUp       bool   `json:"catchingUp"`
	ValidatorAddress string `json:"validatorAddress"`
	VotingPower      int64  `json:"votingPower"`
}

// LedgerNotarySupervisor is the notary process that kingresd keeps running on this server.
type LedgerNotarySupervisor struct {
	Running    bool       `json:"running"`
	Since      *time.Time `json:"since"`
	Restarts   int        `json:"restarts"`
	LastExit   string     `json:"lastExit"`
	LastExitAt *time.Time `json:"lastExitAt"`
	Held       bool       `json:"held"`
}

// LedgerNotaryLog is one aggregate log and the notary. Phase is current, behind, notRegistered, ahead, diverged, equivocating or closed.
type LedgerNotaryLog struct {
	Database       string     `json:"database"`
	Origin         string     `json:"origin"`
	Size           int64      `json:"size"`
	RegisteredSize int64      `json:"registeredSize"`
	Phase          string     `json:"phase"`
	LastSubmitAt   *time.Time `json:"lastSubmitAt"`
	LastError      string     `json:"lastError"`
	ProofSize      int64      `json:"proofSize"`
	ProofAt        *time.Time `json:"proofAt"`
}

// LedgerNotary is what the manager leader knows of the notary.
type LedgerNotary struct {
	Enabled       bool                    `json:"enabled"`
	Configured    bool                    `json:"configured"`
	Node          *LedgerNotaryNode       `json:"node"`
	NodeError     string                  `json:"nodeError"`
	NodeCheckedAt *time.Time              `json:"nodeCheckedAt"`
	DownSeconds   int64                   `json:"downSeconds"`
	Supervisor    *LedgerNotarySupervisor `json:"supervisor"`
	Logs          []LedgerNotaryLog       `json:"logs"`
	Statement     string                  `json:"statement"`
}
