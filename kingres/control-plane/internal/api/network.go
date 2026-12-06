// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// NetworkAccessRule is one pg_hba-style rule.
type NetworkAccessRule struct {
	// Type is host, hostssl, hostnossl or hostgssenc.
	Type string `json:"type"`
	// Databases and Users are names or "all".
	Databases []string `json:"databases"`
	Users     []string `json:"users"`
	// Address is a CIDR or "all".
	Address string `json:"address"`
	// Method is scram-sha-256, cert, reject, gss, ldap or pam.
	Method string `json:"method"`
	// Options are the options of a gss or ldap rule (contract 0.40.0).
	Options *NetworkRuleOptions `json:"options,omitempty"`
	// Comment is free text.
	Comment *string `json:"comment,omitempty"`
}

// NetworkApplyStatus is the application state of the rules on one server.
type NetworkApplyStatus struct {
	// ServerID is the server.
	ServerID string `json:"serverId"`
	// AppliedRevision is the revision applied there.
	AppliedRevision int64 `json:"appliedRevision"`
	// Error is the error of the last attempt.
	Error *string `json:"error"`
	// RejectedRules are the positions (from 0) of the rules that this server writes as reject because its build lacks the method (contract 0.40.0).
	RejectedRules []int `json:"rejectedRules,omitempty"`
}

// NetworkRuleOptions are the options of a rule whose method needs them (contract 0.40.0).
type NetworkRuleOptions struct {
	IncludeRealm    *bool    `json:"includeRealm,omitempty"`
	KrbRealm        string   `json:"krbRealm,omitempty"`
	Map             string   `json:"map,omitempty"`
	Scheme          string   `json:"scheme,omitempty"`
	Servers         []string `json:"servers,omitempty"`
	Port            int      `json:"port,omitempty"`
	StartTLS        bool     `json:"startTls,omitempty"`
	Prefix          string   `json:"prefix,omitempty"`
	Suffix          string   `json:"suffix,omitempty"`
	BaseDN          string   `json:"baseDn,omitempty"`
	SearchAttribute string   `json:"searchAttribute,omitempty"`
	SearchFilter    string   `json:"searchFilter,omitempty"`
	// BindDN and BindPasswordRef are the service account of a search and bind and the reference of its stored password; AcknowledgeClearPassword confirms that the
	// administrator has read what stays exposed: the password is sealed in the store of every server and pg_hba.conf holds only a reference, but code that runs as the
	// service user can read it (contract 0.40.0, phase 16; the wording of 0.3.0, "clear text in pg_hba.conf", is outdated since 0.3.1).
	BindDN                   string `json:"bindDn,omitempty"`
	BindPasswordRef          string `json:"bindPasswordRef,omitempty"`
	AcknowledgeClearPassword bool   `json:"acknowledgeClearPassword,omitempty"`
}

// NetworkAccess is the response of GET /settings/network-access.
type NetworkAccess struct {
	// Revision is the revision of the rule set.
	Revision int64 `json:"revision"`
	// TLSRequired is true when only hostssl and cert rules are accepted.
	TLSRequired bool `json:"tlsRequired"`
	// Rules are the ordered rules.
	Rules []NetworkAccessRule `json:"rules"`
	// ApplyStatus is the per-server application state.
	ApplyStatus []NetworkApplyStatus `json:"applyStatus"`
}

// NetworkAccessUpdateRequest is the body of PUT /settings/network-access.
type NetworkAccessUpdateRequest struct {
	// Revision is the revision the client based its change on.
	Revision int64 `json:"revision"`
	// TLSRequired requires TLS for client connections.
	TLSRequired bool `json:"tlsRequired"`
	// Rules is the complete new list.
	Rules []NetworkAccessRule `json:"rules"`
}

// NetworkAccessCheck is the answer of a dry run of PUT /settings/network-access
// (contract 0.6.0).
type NetworkAccessCheck struct {
	// Valid is always true: a refused change is a problem, not valid=false.
	Valid bool `json:"valid"`
	// Revision is the current revision, which the request matched.
	Revision int64 `json:"revision"`
}
