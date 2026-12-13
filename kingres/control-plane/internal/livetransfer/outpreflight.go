// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The preflight of an outgoing push (design sections 12 and 13), as a pure function of the facts that the keeper reads from the groups
// and from the target. It reads nothing and runs nothing: a test builds the facts, and the report is the same every time for the same
// facts. Every item has a severity: a blocker stops the transfer, an acknowledgement lets it start when the request names the item's
// id, a note only informs.

// Severity of a report item.
type Severity string

const (
	Blocker     Severity = "blocker"
	Acknowledge Severity = "acknowledge"
	Note        Severity = "note"
)

// The ids of the items. An acknowledgement is given by naming its id.
const (
	ItemContainer     = "not_available_in_container"
	ItemTargetVersion = "target_not_ready"
	ItemTargetTables  = "target_tables_exist"
	// ItemTargetObjectExists: a sequence, an enum or a domain that the push would make is on the target already.
	ItemTargetObjectExists = "target_object_exists"
	// ItemTargetObjectMissing: an adopted table needs a sequence, an enum or a domain that is not on the target.
	ItemTargetObjectMissing = "target_object_missing"
	ItemTargetEncoding      = "target_encoding"
	ItemWALLevel            = "wal_level_not_logical"
	ItemSlots               = "slots_insufficient"
	ItemWALHeadroom         = "wal_headroom"
	ItemReplicaIdentity     = "replica_identity_missing"
	ItemRebalance           = "rebalance_running"
	ItemLargeObjects        = "large_objects_present"
	ItemColumnarOrder       = "columnar_order"
	ItemTrustedTarget       = "trusted_target"
	ItemTargetMayLogSecret  = "target_may_log_password"
	ItemNoFailoverSlots     = "no_failover_slots"
	ItemTruncateNotCarried  = "truncate_not_carried"
	ItemLedgerAsData        = "ledger_as_data"
	ItemNotCarried          = "not_carried"
	// ItemSequenceValues: a table uses a sequence; where its value is set on the target (design section 27.16).
	ItemSequenceValues = "sequence_values"
	// ItemDependencyNotCarried: a published table needs a sequence, a type or an extension operator class that the structure of a push does not carry (review N1, N13).
	ItemDependencyNotCarried = "dependency_not_carried"
	ItemWALNotMeasured       = "wal_headroom_not_measured"
	// ItemTransferRoleAnyAddress: the request names no target address, so the role of the transfer is admitted from every address that the network rules of the administrator admit for a password login over TLS.
	ItemTransferRoleAnyAddress = "transfer_role_any_address"
	// ItemTargetAddressRefused: the access rules of the servers would turn the target away from an address that the request names (a rule of a peer server's network comes first).
	ItemTargetAddressRefused = "target_address_refused"
	// ItemDatabaseNameUnsupported: pg_hba.conf cannot carry the name of the database (a space, a comma, a quote, a number sign, a backslash, or a leading + or @).
	ItemDatabaseNameUnsupported = "database_name_unsupported"
	// ItemWideTargetNetwork: a network of the request is wider than /24 (IPv4) or /64 (IPv6).
	ItemWideTargetNetwork = AckWideTargetNetwork
)

// Item is one line of the report.
type Item struct {
	ID       string   `json:"id"`
	Severity Severity `json:"severity"`
	Subject  string   `json:"subject,omitempty"` // a group, a table or a leaf, in the form the console prints
	Detail   string   `json:"detail,omitempty"`  // a sentence made of codes and numbers, never the text of another server
	// Statement is the statement an administrator may run to remove a blocker; the transfer never runs it.
	Statement string `json:"statement,omitempty"`
	// Given is true for an acknowledgement that the request named.
	Given bool `json:"given,omitempty"`
}

// Report is the result of the preflight. It is valid only for its Digest of the input (preflight_stale otherwise).
type Report struct {
	Digest   string `json:"digest"`
	Items    []Item `json:"items"`
	CanStart bool   `json:"canStart"`
}

// GroupFacts is what the keeper read on one group's primary.
type GroupFacts struct {
	Group          int
	Major          int
	WALLevel       string
	MaxSlots       int // max_replication_slots
	UsedSlots      int
	MaxWALSenders  int
	UsedWALSenders int
	WALFreeBytes   int64 // free space of the volume that holds the group's WAL
	WALDeviceBytes int64
}

// LeafFacts is the replica identity of one leaf (a bucket partition or a plain table) on one group.
type LeafFacts struct {
	Group        int
	Schema, Name string // the leaf, as it is named on the group
	Root         string // the table of the transfer that it belongs to, in the form the console prints
	Identity     byte   // pg_class.relreplident: 'd' default, 'n' nothing, 'f' full, 'i' index
	HasPrimary   bool   // the leaf has a primary key (what 'd' uses)
	IndexUsable  bool   // for 'i': the chosen index is unique, immediate and over NOT NULL columns
	// NotCarried says that the structure that a push gives the target has no primary key and no replica identity for the table, so the apply worker of the target
	// could not find the row of an update or a delete however the source is set up.
	NotCarried bool
}

// TargetTable is a table of the transfer that already exists on the target.
type TargetTable struct {
	Schema, Name string
	Empty        bool
}

// TargetFacts is what the connection test and the target's catalog gave.
type TargetFacts struct {
	Major         int
	SyncWorkers   int // max_sync_workers_per_subscription
	EncodingMatch bool
	Existing      []TargetTable
	// SupportExists are the types, domains and sequences that the push would make and that are on the target already ("kind name"); SupportMissing are the ones that an
	// adopted table needs and that are not there (review F5).
	SupportExists  []string
	SupportMissing []string
	// Superuser says that the login of the connection is a superuser of the target: only such a login can set the session settings that keep the replication
	// password out of the target's log and views (SessionHardening). Unknown is false. Logging names what the connection test read of the target's own settings
	// that would write or show the statement (log_statement = all, pg_stat_statements loaded, ...); it is only said in the item, never a text of the target.
	Superuser bool
	Logging   []string
}

// OutInput is everything the report depends on, apart from the acknowledgements.
type OutInput struct {
	Database      string
	Tables        []Table
	Groups        []GroupFacts
	MapGroup      int
	Leaves        []LeafFacts
	Target        TargetFacts
	Container     bool
	Rebalance     bool // a rebalance is running (T-h)
	LargeObjects  int  // the number of large objects over every group
	Columnar      []string
	LedgerTables  []string
	FailoverSlots bool // liveTransfer failover slots are on (T-g)
	AdoptTables   []string
	// TargetAddresses are the networks that the target connects from (canonical); TargetTurnedAway are those of them that the rules of the servers would not admit the role from (instance.TargetAddressesTurnedAway).
	TargetAddresses  []string
	TargetTurnedAway []string
	// Dependencies are what the tables need that the push does not carry: a default from a sequence, a column of a type of the database, an index of an extension.
	Dependencies []TableDependency

	MaxRetainedWALBytes int64 // liveTransfer.maxRetainedWalBytes
	WALFreeMinPercent   int   // liveTransfer.walFreeMinPercent
}

// Digest is the identity of the input: the report is valid for it only. The counters that move on their own (slots and senders in use, large objects, the sync workers of
// the target) are not in it (review N10): what they decide is a blocker of the report, and the recheck refuses a report that cannot start.
// The free space of the WAL volume and the size of the volume (WALFreeBytes, WALDeviceBytes) are such facts too: the free space moves with every write and every
// restart of a group, the size with a resize of the volume, and both decide only the blocker wal_headroom, which the recheck of the prepare evaluates again on the
// bytes of that moment (ADR 0079). A change of the cluster, the tables, the replica identities, the target or the settings is in the digest.
// The acknowledgements are not in it, so that a person can give
// one without making the report stale.
func (in OutInput) Digest() string {
	cp := in
	cp.Groups = append([]GroupFacts(nil), in.Groups...)
	for i := range cp.Groups {
		cp.Groups[i].UsedSlots, cp.Groups[i].UsedWALSenders = 0, 0
		cp.Groups[i].WALFreeBytes, cp.Groups[i].WALDeviceBytes = 0, 0
	}
	cp.LargeObjects, cp.Target.SyncWorkers = 0, 0
	b, _ := json.Marshal(cp)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ReplicaIdentityOK says whether the stream can find the row of an update or delete on a leaf (P7).
func ReplicaIdentityOK(l LeafFacts) bool {
	switch l.Identity {
	case 'f':
		return true
	case 'i':
		return l.IndexUsable
	case 'd':
		return l.HasPrimary
	}
	return false
}

// PreflightOut evaluates the facts. acks are the ids that the request named.
func PreflightOut(in OutInput, acks []string) Report {
	given := map[string]bool{}
	for _, a := range acks {
		given[a] = true
	}
	var items []Item
	add := func(it Item) { items = append(items, it) }

	if in.Container {
		add(Item{ID: ItemContainer, Severity: Blocker, Detail: "a cluster formed by the Kubernetes chart or operator cannot run a live transfer"})
	}
	if in.Target.Major < 16 || in.Target.Major > 19 {
		add(Item{ID: ItemTargetVersion, Severity: Blocker, Subject: "target", Detail: fmt.Sprintf("major %d; a push target is PostgreSQL 16 to 19", in.Target.Major)})
	}
	if !in.Target.EncodingMatch {
		add(Item{ID: ItemTargetEncoding, Severity: Blocker, Subject: "target", Detail: "the target database has another encoding than the cluster's"})
	}
	adopt := map[string]bool{}
	for _, a := range in.AdoptTables {
		adopt[a] = true
	}
	for _, t := range in.Target.Existing {
		name := t.Schema + "." + t.Name
		switch {
		case !adopt[name]:
			add(Item{ID: ItemTargetTables, Severity: Blocker, Subject: name, Detail: "the table exists on the target; nothing is written into data that is there unless the request adopts it"})
		case !t.Empty:
			add(Item{ID: ItemTargetTables, Severity: Blocker, Subject: name, Detail: "an adopted table must be empty"})
		}
	}

	for _, n := range in.Target.SupportExists {
		add(Item{ID: ItemTargetObjectExists, Severity: Blocker, Subject: n, Detail: "the object exists on the target; the push makes it for the tables and never touches one that it did not make"})
	}
	for _, n := range in.Target.SupportMissing {
		add(Item{ID: ItemTargetObjectMissing, Severity: Blocker, Subject: n, Detail: "an adopted table needs this object and it is not on the target; make it there first"})
	}

	need := 1 + in.Target.SyncWorkers
	groupIDs := make([]int, len(in.Groups))
	for i, g := range in.Groups {
		groupIDs[i] = g.Group
	}
	placed, perr := PlacePublications(in.Tables, groupIDs, in.MapGroup)
	if perr != nil {
		add(Item{ID: ItemSlots, Severity: Blocker, Detail: "the tables cannot be placed on the groups"})
	}
	var unmeasured []string
	groups := append([]GroupFacts(nil), in.Groups...)
	sort.Slice(groups, func(i, j int) bool { return groups[i].Group < groups[j].Group })
	for _, g := range groups {
		subj := fmt.Sprintf("group %d", g.Group)
		if g.WALLevel != "logical" {
			add(Item{ID: ItemWALLevel, Severity: Blocker, Subject: subj, Detail: "wal_level is " + g.WALLevel})
		}
		if perr != nil || len(placed[g.Group]) == 0 {
			continue // a group that publishes nothing needs no slot and holds no WAL for this transfer
		}
		if g.WALDeviceBytes == 0 {
			unmeasured = append(unmeasured, subj)
		}
		if g.MaxSlots-g.UsedSlots < need || g.MaxWALSenders-g.UsedWALSenders < need {
			add(Item{ID: ItemSlots, Severity: Blocker, Subject: subj,
				Detail: fmt.Sprintf("needs %d slots and %d senders, free %d and %d", need, need, g.MaxSlots-g.UsedSlots, g.MaxWALSenders-g.UsedWALSenders)})
		}
		reserve := g.WALDeviceBytes / 100 * int64(in.WALFreeMinPercent)
		if g.WALDeviceBytes > 0 && g.WALFreeBytes-reserve < in.MaxRetainedWALBytes*int64(need) {
			add(Item{ID: ItemWALHeadroom, Severity: Blocker, Subject: subj,
				Detail: fmt.Sprintf("the slots may hold %d bytes each (%d slots); free %d, reserved %d", in.MaxRetainedWALBytes, need, g.WALFreeBytes, reserve)})
		}
	}

	if len(unmeasured) > 0 {
		add(Item{ID: ItemWALNotMeasured, Severity: Note, Subject: strings.Join(unmeasured, ", "), Detail: "the free space of the WAL volume is not measured; the cap of liveTransfer.maxRetainedWalBytes is what ends a slot that holds too much"})
	}

	leaves := append([]LeafFacts(nil), in.Leaves...)
	sort.Slice(leaves, func(i, j int) bool {
		if leaves[i].Group != leaves[j].Group {
			return leaves[i].Group < leaves[j].Group
		}
		if leaves[i].Schema != leaves[j].Schema {
			return leaves[i].Schema < leaves[j].Schema
		}
		return leaves[i].Name < leaves[j].Name
	})
	for _, l := range leaves {
		if ReplicaIdentityOK(l) && !l.NotCarried {
			continue
		}
		it := Item{ID: ItemReplicaIdentity, Severity: Blocker, Subject: fmt.Sprintf("group %d: %s.%s", l.Group, l.Schema, l.Name),
			Detail: "an update or delete of table " + l.Root + " would fail once it is published"}
		if l.NotCarried {
			it.Detail = "the structure that is carried to the target has no primary key and no replica identity for table " + l.Root + "; the apply on the target would stop at the first update or delete"
		}
		if q, err := sqlx.QualifiedIdent(l.Schema, l.Name); err == nil {
			it.Statement = "ALTER TABLE " + q.String() + " REPLICA IDENTITY FULL"
		}
		add(it)
	}

	seenDep := map[string]bool{}
	var seqTables []string
	for _, d := range in.Dependencies {
		if d.Carried {
			seqTables = append(seqTables, d.Table)
			continue
		}
		k := d.Table + "\x00" + d.Reason
		if seenDep[k] {
			continue
		}
		seenDep[k] = true
		add(Item{ID: ItemDependencyNotCarried, Severity: Blocker, Subject: d.Table,
			Detail: d.Reason + "; a push carries no composite or range type, no type of an extension and no operator class of an extension, so the table could not be made on the target"})
	}
	if len(seqTables) > 0 {
		add(Item{ID: ItemSequenceValues, Severity: Note, Subject: joinSorted(dedupe(seqTables)), Detail: fmt.Sprintf("the sequences of these tables are made on the target and their values are set by the cluster to the largest value of any group plus %d, every %d minutes while the transfer streams and at the cutover and the finish; stop the application, call set-sequences (setLiveTransferSequences), check that every sequence is ok, then switch over", SequenceMargin, SequenceSyncMinutes)})
	}
	if in.Rebalance {
		add(Item{ID: ItemRebalance, Severity: Blocker, Detail: "a rebalance is running; an outgoing transfer cannot give way to a bucket move"})
	}
	if in.LargeObjects > 0 {
		it := Item{ID: ItemLargeObjects, Severity: Blocker, Detail: fmt.Sprintf("%d large objects are not carried", in.LargeObjects)}
		if given[ItemLargeObjects] {
			it.Severity, it.Given = Acknowledge, true
		}
		add(it)
	}
	if len(in.Columnar) > 0 {
		add(Item{ID: ItemColumnarOrder, Severity: Acknowledge, Subject: joinSorted(in.Columnar), Given: given[ItemColumnarOrder],
			Detail: "columnar tables are decoded from inserts only and the order of their changes against other tables of one transaction is not statement order"})
	}
	if len(in.TargetAddresses) == 0 {
		add(Item{ID: ItemTransferRoleAnyAddress, Severity: Acknowledge, Subject: "target", Given: given[ItemTransferRoleAnyAddress],
			Detail: "no target address is named, so the replication login of the transfer is admitted from every address that the network rules admit for a password login over TLS, not from the target only; name the addresses of the target (targetAddresses) to limit it"})
	}
	if err := instance.DatabaseNameFitsHBA(in.Database); err != nil {
		add(Item{ID: ItemDatabaseNameUnsupported, Severity: Blocker, Subject: in.Database,
			Detail: "pg_hba.conf cannot carry the name of this database, so the access rules of the replication login cannot be written"})
	}
	for _, a := range in.TargetTurnedAway {
		add(Item{ID: ItemTargetAddressRefused, Severity: Blocker, Subject: a,
			Detail: "the access rules of the servers would turn the login of the transfer away from this address (a rule of the network of a server of the cluster comes first and asks for a certificate)"})
	}
	if wide := instance.WideTargetNetworks(in.TargetAddresses); len(wide) > 0 {
		add(Item{ID: ItemWideTargetNetwork, Severity: Acknowledge, Subject: joinSorted(wide), Given: given[ItemWideTargetNetwork],
			Detail: "a target network wider than /24 (IPv4) or /64 (IPv6) admits the login of the transfer from every address in it"})
	}
	add(Item{ID: ItemTrustedTarget, Severity: Acknowledge, Subject: "target", Given: given[ItemTrustedTarget],
		Detail: "the target's administrators hold the replication login of the cluster and see the subscription text"})
	if !in.Target.Superuser {
		// A login that is not a superuser cannot silence the target's log and views, and the default log_min_error_statement writes the whole statement, password
		// included, when CREATE SUBSCRIPTION fails. It is asked at every start (the owner's decision Q4 A of the credential store), never remembered.
		detail := "the login is not a superuser of the target, so the replication password may be written to the target's log and statistics, whatever its settings look like"
		if len(in.Target.Logging) > 0 {
			detail += " (read: " + joinSorted(in.Target.Logging) + ")"
		}
		for _, l := range in.Target.Logging {
			if strings.HasPrefix(l, "ext:") {
				detail += "; an extension that logs by itself (marked ext:) cannot be switched off by a login and writes the statement whatever the settings say"
				break
			}
		}
		add(Item{ID: ItemTargetMayLogSecret, Severity: Acknowledge, Subject: "target", Given: given[ItemTargetMayLogSecret], Detail: detail})
	}

	if !in.FailoverSlots {
		add(Item{ID: ItemNoFailoverSlots, Severity: Note, Detail: "a failover of a group ends the transfer"})
	}
	add(Item{ID: ItemTruncateNotCarried, Severity: Note, Detail: "TRUNCATE is not carried; the comparison at the cutover finds a table that was truncated meanwhile"})
	if len(in.LedgerTables) > 0 {
		add(Item{ID: ItemLedgerAsData, Severity: Note, Subject: joinSorted(in.LedgerTables), Detail: "ledger tables are carried as data; the copy has no history that proves the data was not changed before"})
	}
	add(Item{ID: ItemNotCarried, Severity: Note, Detail: "roles, grants, ownership, functions, triggers, views, foreign keys, check and exclusion constraints and the time-partition policies are not carried; sequences, enum types and domains that the tables use are carried"})

	can := true
	for _, it := range items {
		if it.Severity == Blocker || (it.Severity == Acknowledge && !it.Given) {
			can = false
		}
	}
	return Report{Digest: in.Digest(), Items: items, CanStart: can}
}

// Stale reports whether a report was made for another input than the one that is current now (preflight_stale).
func (r Report) Stale(in OutInput) bool { return r.Digest != in.Digest() }

func joinSorted(s []string) string {
	c := append([]string(nil), s...)
	sort.Strings(c)
	return strings.Join(c, ", ")
}

// TableDependency is one thing that a table of the transfer needs; unless Carried, the structure of a push does not make it on the target (review N1, N13). Reason is a
// sentence made of names of this cluster.
type TableDependency struct {
	Table  string `json:"table"`
	Reason string `json:"reason"`
	// Carried is true for what a push does make on the target (a sequence, an enum or a domain, design section 27.16): it is not a blocker, and a sequence makes the note
	// ItemSequenceValues.
	Carried bool `json:"carried,omitempty"`
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
