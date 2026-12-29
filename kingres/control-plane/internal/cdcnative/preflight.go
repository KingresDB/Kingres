// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcnative

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/intransfer"
)

// Severity of an item of the preflight.
const (
	SevBlocker     = "blocker"     // the mirror cannot start
	SevAcknowledge = "acknowledge" // it cannot start until the person names the item in `acknowledge`
	SevNote        = "note"        // shown, nothing to do
)

// The ids of the items. An id that ends in ":<subject>" is the acknowledgement code of the closed list of the design (section 16).
const (
	ItemVersion        = "source_version_unsupported"
	ItemWALLevel       = "source_not_ready:wal_level"
	ItemReplication    = "source_not_ready:replication_role"
	ItemNoCreate       = "source_not_ready:create_privilege"
	ItemNotOwner       = "source_not_ready:table_owner"
	ItemSlots          = "source_not_ready:slots"
	ItemSenders        = "source_not_ready:senders"
	ItemNoTables       = "source_not_ready:no_tables"
	ItemNoKey          = "tables_without_key"
	ItemInsertOnly     = "insert_only"
	ItemUnlogged       = "type_refused:unlogged_table"
	ItemIdentityFull   = "type_refused:replica_identity_full"
	ItemDeferrableKey  = "type_refused:deferrable_key"
	ItemReservedSchema = "name_refused:reserved_schema"
	ItemLogMessage     = "source_log_message"
	ItemNoEmit         = "source_not_ready:emit_message_privilege"
	ItemRetentionCap   = "retention_by_cap"
	ItemNotTested      = "managed_services_untested"
	// ItemGenerated: the values of a generated column are not carried. The subject is schema.table.column. ItemGeneratedKey: such a column is part of the key.
	ItemGenerated    = "generated_not_carried"
	ItemGeneratedKey = "type_refused:generated_key"
	// ItemTargetMissing: the target database of the mirror does not exist (a blocker, added by the driver, which owns the target session).
	ItemTargetMissing = "target_not_ready:database_missing"
)

// Item is one line of the report.
type Item struct {
	ID       string `json:"id"`
	Severity string `json:"severity"`
	Subject  string `json:"subject,omitempty"`
	Text     string `json:"text"`
	// Given is set on an acknowledgement item that the request names.
	Given bool `json:"given,omitempty"`
}

// Report is the preflight of a PostgreSQL source (design section 9, "PostgreSQL (15 to 19; native)"). It is a pure function of the facts and the request.
type Report struct {
	Items []Item `json:"items"`
	// Methods is the way each selected table is copied: initial (one consistent copy before the stream, phase 24's) or incremental (chunks between watermarks, section 7).
	Methods map[string]string `json:"methods"`
	Digest  string            `json:"digest"`
}

// Blockers is the number of blockers, and Open the number of acknowledgement items not given.
func (r Report) Blockers() (blockers, open int) {
	for _, it := range r.Items {
		switch {
		case it.Severity == SevBlocker:
			blockers++
		case it.Severity == SevAcknowledge && !it.Given:
			open++
		}
	}
	return
}

// PreflightRequest is what the person and the settings add to the facts.
type PreflightRequest struct {
	// Acknowledged is the closed list of codes of the request.
	Acknowledged map[string]bool
	// SnapshotMode is initial, incremental or auto (the mirror's snapshot_mode); IncrementalMinBytes is cdc.snapshot.incrementalMinBytes.
	SnapshotMode        string
	IncrementalMinBytes int64
	// CanEmitMessage is whether the source's role has EXECUTE on pg_logical_emit_message (read from the catalog, never by trying: trial X8).
	CanEmitMessage bool
	// InsertOnly are the tables ("schema.table") that the request declares append-only.
	InsertOnly map[string]bool
}

// MinMajor and MaxMajor are the supported majors of a PostgreSQL source.
const (
	MinMajor = 15
	MaxMajor = 19
)

// NoKeyText says why a table of a PostgreSQL source without a key is refused and what to do.
func NoKeyText(table string) string {
	return "The table " + table + " has no primary key that the copy and the changes can use, and a table without one cannot be mirrored (also not as insert-only). " +
		"Add a primary key at the source (with the default replica identity) and run the preflight again, or leave the table out of the mirror."
}

// NoPrimaryKeyText refuses a table that has a replica identity index and no primary key and is not declared append-only: its start would fail.
func NoPrimaryKeyText(table string) string {
	return "The table " + table + " has a replica identity index and no primary key: it can be mirrored only as append-only (insertOnly), and its UPDATE and DELETE are then left out. " +
		"Add a primary key at the source, declare the table insertOnly, or leave it out of the mirror."
}

// DeferrableKeyText refuses a table whose primary key is deferrable.
func DeferrableKeyText(table string) string {
	return "The primary key of the table " + table + " is deferrable, and the source does not identify changed rows by such a key: publishing the table would make the application's own UPDATE and DELETE on it fail. " +
		"Make the key NOT DEFERRABLE (drop the constraint and add it again) or leave the table out of the mirror."
}

// TableRefusal is a blocker about the key of one table.
type TableRefusal struct{ Table, Code, Text string }

// KeyRefusals returns the blockers that the preflight has about the keys of the tables of the facts; insertOnly is by table ("schema.table").
func KeyRefusals(f intransfer.SourceFacts, insertOnly map[string]bool) []TableRefusal {
	var out []TableRefusal
	for _, it := range PGPreflight(f, PreflightRequest{CanEmitMessage: true, InsertOnly: insertOnly}).Items {
		if it.Severity == SevBlocker && (it.ID == ItemNoKey || it.ID == ItemDeferrableKey) {
			out = append(out, TableRefusal{it.Subject, it.ID, it.Text})
		}
	}
	return out
}

// PGPreflight makes the report. The tables are the selected ones of the facts (f.Selected).
func PGPreflight(f intransfer.SourceFacts, req PreflightRequest) Report {
	var r Report
	r.Methods = map[string]string{}
	add := func(id, sev, subject, text string) {
		it := Item{ID: id, Severity: sev, Subject: subject, Text: text}
		if sev == SevAcknowledge {
			it.Given = req.Acknowledged[AckCode(id, subject)]
		}
		r.Items = append(r.Items, it)
	}
	if f.Major < MinMajor || f.Major > MaxMajor {
		add(ItemVersion, SevBlocker, "", fmt.Sprintf("The source is PostgreSQL %d; versions %d to %d are supported.", f.Major, MinMajor, MaxMajor))
	}
	if f.WALLevel != "logical" {
		add(ItemWALLevel, SevBlocker, "", fmt.Sprintf("wal_level is %q at the source; it must be logical (a restart of the source is needed to change it).", f.WALLevel))
	}
	if !f.Replication && !f.Super {
		add(ItemReplication, SevBlocker, "", "The login of the source needs the REPLICATION attribute (and SELECT on the tables).")
	}
	if f.NoCreate {
		// the start makes two publications on the source (CREATE PUBLICATION needs CREATE on the database) and fails with "permission denied for database" without it
		add(ItemNoCreate, SevBlocker, "", "The login of the source needs CREATE on the database (the start makes the publications there): GRANT CREATE ON DATABASE <database> TO <login>;")
	}
	if f.MaxSlots-f.UsedSlots < 1 {
		add(ItemSlots, SevBlocker, "", fmt.Sprintf("The source has no free replication slot (%d of %d are used).", f.UsedSlots, f.MaxSlots))
	}
	if f.MaxSenders-f.UsedSenders < 1 {
		add(ItemSenders, SevBlocker, "", fmt.Sprintf("The source has no free WAL sender (%d of %d are used).", f.UsedSenders, f.MaxSenders))
	}
	if len(f.Selected) == 0 {
		add(ItemNoTables, SevBlocker, "", "No table is selected.")
	}
	large := false
	for _, q := range f.Selected {
		t, ok := f.Table(q)
		if !ok {
			continue
		}
		if s, _, ok := strings.Cut(q, "."); ok && (s == "kingres" || strings.HasPrefix(s, "kingres_") || s == "pg_catalog" || s == "information_schema") {
			add(ItemReservedSchema, SevBlocker, q, "The schema of the table is one that the product keeps for itself (kingres, kingres_*) and cannot be mirrored.")
			continue
		}
		if t.NotOwned {
			// CREATE PUBLICATION ... FOR TABLE needs the owner of the table (or a member of its owner role)
			add(ItemNotOwner, SevBlocker, q, "The login of the source does not own the table, and the start makes a publication for it: ALTER TABLE "+q+" OWNER TO <login>; or make the login a member of the owner role.")
		}
		// before the switch: a table without a key is mirrored insert-only and leaves the loop there; its generated columns are asked for too
		var lost []string
		for _, c := range t.Columns {
			if !c.Generated || c.Stored && f.Major >= GeneratedPublishedMajor {
				continue
			}
			lost = append(lost, c.Name)
			why := "a virtual generated column is not published by PostgreSQL"
			if c.Stored {
				why = fmt.Sprintf("PostgreSQL %d does not publish generated columns (%d and later do)", f.Major, GeneratedPublishedMajor)
			}
			add(ItemGenerated, SevAcknowledge, q+"."+c.Name, "The values of the generated column "+c.Name+" of "+q+" are not carried: "+why+
				". The column of the target is made as an ordinary column and stays NULL; compute it on the target after the finish.")
		}
		switch {
		case t.Persistence == 'u':
			add(ItemUnlogged, SevBlocker, q, "An unlogged table is not in the log, so it cannot be mirrored.")
			continue
		case t.Identity == 'f':
			add(ItemIdentityFull, SevBlocker, q, "REPLICA IDENTITY FULL is not supported (the key of a row is the key of the table).")
			continue
		case t.DeferrableKey:
			add(ItemDeferrableKey, SevBlocker, q, DeferrableKeyText(q))
			continue
		case !t.HasKey:
			// rule T-key: the first copy reads a table in chunks in the order of its key, so a table without one cannot be copied, not even as insert-only. HasKey is the
			// key the reader uses: the primary key under the default replica identity, or the index named by REPLICA IDENTITY USING INDEX.
			add(ItemNoKey, SevBlocker, q, NoKeyText(q))
			continue
		}
		// a replica identity index without a primary key: the table of the target has no key to match an update or a delete by, so only inserts are carried
		if t.Identity == 'i' && !t.PrimaryKey {
			if !req.InsertOnly[q] {
				add(ItemNoKey, SevBlocker, q, NoPrimaryKeyText(q))
				continue
			}
			add(ItemInsertOnly, SevAcknowledge, q, "The table "+q+" has no primary key, only a replica identity index: its inserts are mirrored, and its UPDATE and DELETE are left out of the target.")
		}
		for _, k := range t.KeyColumns {
			if slices.Contains(lost, k) {
				add(ItemGeneratedKey, SevBlocker, q, "The key of the table holds the generated column "+k+", whose values are not carried, so no row could be found by its key.")
				break
			}
		}
		m := "initial"
		switch req.SnapshotMode {
		case "incremental":
			m = "incremental"
		case "", "auto":
			if req.IncrementalMinBytes > 0 && t.SizeBytes >= req.IncrementalMinBytes {
				m = "incremental"
			}
		}
		if m == "incremental" {
			large = true
		}
		r.Methods[q] = m
	}
	if large {
		// the watermark is a message written to the source's log: a write to the source, so it needs the person's word (decision P25-10); without it a large table is
		// copied by the initial copy under the retention bound
		if !req.CanEmitMessage {
			add(ItemNoEmit, SevBlocker, "", "The incremental snapshot needs EXECUTE on pg_logical_emit_message at the source; grant it, or choose the initial snapshot.")
		}
		add(ItemLogMessage, SevAcknowledge, "", "The incremental snapshot writes one small message per chunk into the source's log (no table, no object).")
		if !req.Acknowledged[ItemLogMessage] {
			for q, m := range r.Methods {
				if m == "incremental" {
					r.Methods[q] = "initial"
				}
			}
		}
	}
	if f.MaxSlotWALKeep == "" || f.MaxSlotWALKeep == "-1" {
		add(ItemRetentionCap, SevNote, "", "max_slot_wal_keep_size is not set at the source: the slot holds the log until the cap of the cluster (cdc.maxRetainedWalBytes) drops it; the free space of the source's WAL device is not visible to this product.")
	} else {
		add(ItemRetentionCap, SevNote, "", "max_slot_wal_keep_size at the source is "+f.MaxSlotWALKeep+"; a slot that falls behind it is invalidated and the mirror is lost (position_lost).")
	}
	add(ItemNotTested, SevNote, "", "Only self-managed PostgreSQL servers are tested; a managed service may work (decision P25-9).")
	r.Finish()
	return r
}

// AckCode is the code of the closed list that names an acknowledgement item.
func AckCode(id, subject string) string {
	switch id {
	case ItemInsertOnly:
		return "insert_only:" + subject
	}
	if subject != "" && !strings.Contains(id, ":") {
		return id + ":" + subject
	}
	return id
}

// CanEmitMessageQuery reads, from the catalog and without trying the write, whether the source's role may call pg_logical_emit_message (trial X8). It names no signature:
// PostgreSQL 17 and later have (boolean, text, text, boolean DEFAULT false), 15 and 16 have (boolean, text, text) and a bytea form, and has_function_privilege on a signature the
// server does not have fails with 42883. The query takes every function of that name whose first three arguments are (boolean, text, text); an absent function gives false.
const CanEmitMessageQuery = `SELECT COALESCE(bool_or(has_function_privilege(p.oid, 'EXECUTE')), false) FROM pg_catalog.pg_proc p
WHERE p.pronamespace = 'pg_catalog'::regnamespace AND p.proname = 'pg_logical_emit_message' AND p.pronargs >= 3
AND p.proargtypes[0] = 'boolean'::regtype AND p.proargtypes[1] = 'text'::regtype AND p.proargtypes[2] = 'text'::regtype`

// Finish sorts the items and sets the digest of the report: of the items (id, severity, subject, whether it is given) and the methods, so that a change of the source or of
// the acknowledgements makes another digest.
func (r *Report) Finish() {
	sort.SliceStable(r.Items, func(i, j int) bool { return r.Items[i].ID+r.Items[i].Subject < r.Items[j].ID+r.Items[j].Subject })
	h := sha256.New()
	for _, it := range r.Items {
		fmt.Fprintf(h, "%s\x00%s\x00%s\x00%t\n", it.ID, it.Severity, it.Subject, it.Given)
	}
	keys := make([]string, 0, len(r.Methods))
	for k := range r.Methods {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\n", k, r.Methods[k])
	}
	r.Digest = hex.EncodeToString(h.Sum(nil))
}
