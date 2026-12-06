// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package api

// The adoption of an existing database (issue 59, ADR 0070; contract revision 0.91.0, a placeholder that the integrator numbers at the merge).

// The severities of a check of the preflight of an adoption.
const (
	// AdoptionRefuse: the adoption cannot go on.
	AdoptionRefuse = "refuse"
	// AdoptionWarn: the adoption can go on when the request lists the code in acknowledge.
	AdoptionWarn = "warn"
	// AdoptionInfo: stated, nothing to do.
	AdoptionInfo = "info"
)

// AdoptionCheck is one check of the preflight.
type AdoptionCheck struct {
	// Code names the check (name_unsupported, ledger_stale, ...).
	Code string `json:"code"`
	// Severity is refuse, warn or info.
	Severity string `json:"severity"`
	// Message says what the check found and what to do.
	Message string `json:"message"`
	// Object names what the check is about (a schema, an extension, a role), empty when it is the database.
	Object string `json:"object,omitempty"`
	// Servers are the servers the check concerns; empty when it concerns the cluster.
	Servers []string `json:"servers,omitempty"`
}

// AdoptionLedger is what the preflight found of the ledger of the database.
type AdoptionLedger struct {
	Present bool    `json:"present"`
	Version *string `json:"version"`
	// ChainID is the identity of the chain in hex, null when there is no ledger.
	ChainID *string `json:"chainId"`
}

// AdoptionDetected is what the preflight read from the database.
type AdoptionDetected struct {
	Owner     string `json:"owner"`
	Encoding  string `json:"encoding"`
	LcCollate string `json:"lcCollate"`
	LcCtype   string `json:"lcCtype"`
	// LocaleProvider is libc, icu or builtin.
	LocaleProvider string `json:"localeProvider"`
	// Durability is async, sync or syncApply; null when synchronous_commit of the database has another value.
	Durability *string        `json:"durability"`
	Ledger     AdoptionLedger `json:"ledger"`
	Extensions []string       `json:"extensions"`
	// ExistsOn are the servers where the database exists; MissingOn the servers where it does not. Adoption creates no database on any server.
	ExistsOn  []string `json:"existsOn"`
	MissingOn []string `json:"missingOn"`
}

// DatabaseAdoptionPreflight is the answer of getDatabaseAdoption.
type DatabaseAdoptionPreflight struct {
	// Adoptable is true when no check refuses.
	Adoptable bool             `json:"adoptable"`
	Checks    []AdoptionCheck  `json:"checks"`
	Detected  AdoptionDetected `json:"detected"`
}

// AdoptGeneral is the general part of an adoption request.
type AdoptGeneral struct {
	// Owner is the new owner role; empty keeps the owner.
	Owner string `json:"owner,omitempty"`
}

// AdoptLedger is the ledger part of an adoption request.
type AdoptLedger struct {
	// Mode is off or optIn; a database that has the ledger needs optIn.
	Mode                  string `json:"mode,omitempty"`
	DigestIntervalSeconds int    `json:"digestIntervalSeconds,omitempty"`
}

// AdoptReplication is the replication part of an adoption request.
type AdoptReplication struct {
	// Durability is async, sync or syncApply; empty keeps what the database has.
	Durability string `json:"durability,omitempty"`
}

// AdoptDatabaseRequest is the body of adoptDatabase.
type AdoptDatabaseRequest struct {
	// Confirm is the name of the database, typed again.
	Confirm     string            `json:"confirm"`
	General     *AdoptGeneral     `json:"general,omitempty"`
	Ledger      *AdoptLedger      `json:"ledger,omitempty"`
	Replication *AdoptReplication `json:"replication,omitempty"`
	// Acknowledge lists the codes of the warnings that the administrator accepts.
	Acknowledge []string `json:"acknowledge,omitempty"`
}

// UnmanagedDatabase is a database that exists and has no row of the control plane.
type UnmanagedDatabase struct {
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	Encoding  string `json:"encoding"`
	SizeBytes int64  `json:"sizeBytes"`
	// Adoptable is true when the preflight has no refusal; RefusalCount is the number of refusals.
	Adoptable    bool `json:"adoptable"`
	RefusalCount int  `json:"refusalCount"`
}

// UnmanagedDatabaseList is the answer of listUnmanagedDatabases.
type UnmanagedDatabaseList struct {
	Items []UnmanagedDatabase `json:"items"`
}

// DatabaseAdoptionRecord is how a database came under the control plane (Database.adoption).
type DatabaseAdoptionRecord struct {
	AdoptedAt Time   `json:"adoptedAt"`
	AdoptedBy string `json:"adoptedBy"`
	TaskID    *int64 `json:"taskId"`
}
