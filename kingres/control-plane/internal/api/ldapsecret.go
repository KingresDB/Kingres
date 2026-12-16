// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

import (
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"
)

// The stored LDAP bind password (contract 0.40.0, phase 16, design 4.3a A.7). No answer type has a password member: the password enters through the write-only
// request and is never returned.

// LdapBindSecretTuple is where a stored bind password may be sent.
type LdapBindSecretTuple struct {
	Servers  []string `json:"servers"`
	Scheme   string   `json:"scheme"`
	Port     int      `json:"port"`
	StartTLS bool     `json:"startTls"`
	BindDN   string   `json:"bindDn"`
	BaseDN   string   `json:"baseDn"`
}

// LdapBindSecretWriteRequest is the body of setLdapBindSecret. Password prints as [redacted] with every verb and in JSON.
type LdapBindSecretWriteRequest struct {
	Password                 secretstore.Password `json:"password"`
	Servers                  []string             `json:"servers"`
	Scheme                   string               `json:"scheme,omitempty"`
	Port                     int                  `json:"port,omitempty"`
	StartTLS                 bool                 `json:"startTls,omitempty"`
	BindDN                   string               `json:"bindDn"`
	BaseDN                   string               `json:"baseDn,omitempty"`
	AcknowledgeClearPassword bool                 `json:"acknowledgeClearPassword"`
}

// LdapBindSecretActivationRequest is the body of activateLdapBindSecret.
type LdapBindSecretActivationRequest struct {
	Generation int64 `json:"generation"`
}

// LdapBindPasswordConfirmation is the optional body of confirmLdapBindPasswordChanged.
type LdapBindPasswordConfirmation struct {
	// ServerID is absent for every server; a member that is present has to be a server id (1 to 255 characters).
	ServerID *string `json:"serverId,omitempty"`
}

// LdapBindPasswordConfirmationResult lists the servers whose reminder was cleared.
type LdapBindPasswordConfirmationResult struct {
	Cleared []string `json:"cleared"`
}

// The states of LdapBindSecretServerState.
const (
	SecretCurrent    = "current"
	SecretBehind     = "behind"
	SecretStagedOnly = "stagedOnly"
	SecretMissing    = "missing"
	SecretUnreadable = "unreadable"
	SecretTombstoned = "tombstoned"
	SecretUnknown    = "unknown"
)

// LdapBindSecretServerState is what one server holds of a reference.
type LdapBindSecretServerState struct {
	ServerID         string `json:"serverId"`
	State            string `json:"state"`
	ActiveGeneration int64  `json:"activeGeneration"`
	StagedGeneration int64  `json:"stagedGeneration"`
}

// LdapBindSecret is the metadata of a stored bind password.
type LdapBindSecret struct {
	SecretID         string                      `json:"secretId"`
	ActiveGeneration int64                       `json:"activeGeneration"`
	StagedGeneration int64                       `json:"stagedGeneration"`
	Tuple            LdapBindSecretTuple         `json:"tuple"`
	TupleDigest      string                      `json:"tupleDigest"`
	ReferencedBy     int                         `json:"referencedBy"`
	Servers          []LdapBindSecretServerState `json:"servers"`
	SetBy            string                      `json:"setBy"`
	SetAt            time.Time                   `json:"setAt"`
	PendingReminders []string                    `json:"pendingReminders,omitempty"`
}

// LdapBindSecretList is the answer of listLdapBindSecrets.
type LdapBindSecretList struct {
	Items []LdapBindSecret `json:"items"`
}
