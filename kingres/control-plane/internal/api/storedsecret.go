// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import "time"

// The shared credential store (contract 0.43.0; ADR 0067, design credential-store-040.md section 9.2). No type has a member that holds a value,
// a sealed value or a number derived from one: the answers are the state of the store, never its contents.

// StoredSecretOwner is the record that references a secret.
type StoredSecretOwner struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// The states of StoredSecretServerState.
const (
	StoredSecretOK              = "ok"
	StoredSecretBehind          = "behind"
	StoredSecretMissing         = "missing"
	StoredSecretUnreadable      = "unreadable"
	StoredSecretBindingMismatch = "bindingMismatch"
	StoredSecretStaged          = "staged"
	StoredSecretUnreachable     = "unreachable"
)

// StoredSecretServerState is what one server holds of a secret.
type StoredSecretServerState struct {
	ServerID         string `json:"serverId"`
	State            string `json:"state"`
	ActiveGeneration int64  `json:"activeGeneration"`
	StagedGeneration int64  `json:"stagedGeneration"`
}

// StoredSecret is the metadata of a secret of the shared credential store.
type StoredSecret struct {
	SecretID         string                    `json:"secretId"`
	Kind             string                    `json:"kind"`
	Audience         string                    `json:"audience"`
	Owner            StoredSecretOwner         `json:"owner"`
	ActiveGeneration int64                     `json:"activeGeneration"`
	StagedGeneration int64                     `json:"stagedGeneration"`
	Version          string                    `json:"version"`
	UpdatedAt        time.Time                 `json:"updatedAt"`
	UpdatedBy        string                    `json:"updatedBy"`
	LastUsedAt       *time.Time                `json:"lastUsedAt,omitempty"`
	Servers          []StoredSecretServerState `json:"servers"`
	PendingReminders []string                  `json:"pendingReminders,omitempty"`
}

// StoredSecretList is the answer of listSecrets.
type StoredSecretList struct {
	Items []StoredSecret `json:"items"`
}

// StoredSecretRotationConfirmation is the optional body of confirmSecretRotated.
type StoredSecretRotationConfirmation struct {
	// ServerID is absent for every server; a member that is present has to be a server id (1 to 255 characters).
	ServerID *string `json:"serverId,omitempty"`
}

// StoredSecretRotationConfirmationResult lists the servers whose reminder was cleared.
type StoredSecretRotationConfirmationResult struct {
	Cleared []string `json:"cleared"`
}
