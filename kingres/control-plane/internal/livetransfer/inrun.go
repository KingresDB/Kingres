// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The incoming direction as pure parts and steps over fakes (design sections 11 and 13). The preflight of the source is a function of
// facts; the steps are methods of InRun over seams, as OutRun is. The copier, the receiver and the applier that talk to PostgreSQL are
// not here: they need a server.

// The ids of the items that only the incoming preflight has.
const (
	ItemSourceVersion   = "source_version_unsupported"
	ItemSourceNotReady  = "source_not_ready"
	ItemSourceRole      = "role_lacks_rights"
	ItemTablesNoKey     = "tables_without_key"
	ItemTableTooBig     = "table_without_key_too_large"
	ItemUnloggedTable   = "table_not_streamable"
	ItemExtension       = "extension_not_supported"
	ItemForeignPub      = "publication_not_safe"
	ItemTruncateNotPub  = "truncate_not_published"
	ItemSpace           = "not_enough_space"
	ItemLedgerRestart   = "ledger_restart"
	ItemSchemaRefused   = "schema_unrecognised"
	ItemDeferrableKey   = "deferrable_key"
	insertOnlyPrefix    = "insert_only:"
	maxKeylessTableSize = int64(2) << 30
)

// SourceTable is what the preflight read of one table of the source.
type SourceTable struct {
	Schema, Name string
	HasKey       bool // a primary key, or a unique index usable as the replica identity
	// DeferrableKey: the primary key is deferrable, so a publication that publishes updates would make the source's own UPDATE and DELETE fail.
	DeferrableKey bool
	Persistence   byte // pg_class.relpersistence: p permanent, u unlogged, t temporary
	SizeBytes     int64
	// NotOwned: the role of the session neither owns the table nor is a member of its owner (CREATE PUBLICATION needs ownership of every table it names).
	NotOwned bool
}

// SourcePublication is what the preflight read of a publication that the source's administrator made.
type SourcePublication struct {
	Name                   string
	Insert, Update, Delete bool
	// Truncate is pubtruncate: when false, a TRUNCATE on the source is not carried.
	Truncate                    bool
	AllTables                   bool
	HasRowFilter, HasColumnList bool
	Tables                      []string // schema.name that it names
}

// InInput is everything the report of an incoming transfer depends on, apart from the acknowledgements.
type InInput struct {
	Major         int
	WALLevel      string
	MaxSlots      int
	UsedSlots     int
	MaxSenders    int
	UsedSenders   int
	CopyWorkers   int
	Replication   bool // the role has REPLICATION or is a superuser
	CanLogin      bool
	Tables        []SourceTable
	Selected      []string // schema.name chosen for the transfer
	Extensions    []string // installed extensions of the source
	AllowedExt    []string // the closed list of the import
	LargeObjects  int
	FreeBytes     int64 // free space of the data nodes of the cluster, after the margin
	Publication   *SourcePublication
	RefusedSchema []string // kinds of objects the shape grammar refuses (functions, triggers, rules, and so on), by kind
	// NoCreate: the role has no CREATE on the database of the source (it cannot make the publication).
	NoCreate bool
	// StructureDigests is the digest of every table of the source (schema.name to hex), so a change of structure between the report and the start makes the report stale.
	StructureDigests map[string]string
	// Ledger is the mode (append_only or updatable) of every selected table that the administrator marked to become a ledger table at the finish.
	Ledger map[string]string
}

// PreflightIn evaluates the facts of a source. acks are the ids that the request named; an item of insert-only tables is named
// insert_only:<schema.name> for each table.
func PreflightIn(in InInput, acks []string) Report {
	given := map[string]bool{}
	for _, a := range acks {
		given[a] = true
	}
	var items []Item
	add := func(it Item) { items = append(items, it) }
	if in.Major < 15 || in.Major > 19 {
		add(Item{ID: ItemSourceVersion, Severity: Blocker, Detail: fmt.Sprintf("major %d; a source is PostgreSQL 15 to 19", in.Major)})
	}
	if in.WALLevel != "logical" {
		add(Item{ID: ItemSourceNotReady, Severity: Blocker, Detail: "wal_level is " + in.WALLevel, Statement: "ALTER SYSTEM SET wal_level = logical"})
	}
	need := 1 + in.CopyWorkers
	if in.MaxSlots-in.UsedSlots < need || in.MaxSenders-in.UsedSenders < need {
		add(Item{ID: ItemSourceNotReady, Severity: Blocker, Detail: fmt.Sprintf("needs %d slots and %d senders, free %d and %d", need, need, in.MaxSlots-in.UsedSlots, in.MaxSenders-in.UsedSenders)})
	}
	if !in.Replication || !in.CanLogin {
		add(Item{ID: ItemSourceRole, Severity: Blocker, Detail: "the role needs LOGIN and REPLICATION (or superuser) to create the slot"})
	}
	sel := map[string]bool{}
	for _, s := range in.Selected {
		sel[s] = true
	}
	tabs := append([]SourceTable(nil), in.Tables...)
	sort.Slice(tabs, func(i, j int) bool {
		return tabs[i].Schema+"."+tabs[i].Name < tabs[j].Schema+"."+tabs[j].Name
	})
	var total int64
	for _, t := range tabs {
		name := t.Schema + "." + t.Name
		if !sel[name] {
			continue
		}
		total += t.SizeBytes
		if t.Schema == "kingres" || strings.HasPrefix(t.Schema, "kingres_") {
			add(Item{ID: ItemSchemaRefused, Severity: Blocker, Subject: name, Detail: "a schema named kingres or kingres_* belongs to the cluster (the progress of the stream lives in kingres_transfer)"})
		}
		if t.Persistence != 'p' {
			add(Item{ID: ItemUnloggedTable, Severity: Blocker, Subject: name, Detail: "an unlogged or temporary table is not on a stream"})
		}
		if t.DeferrableKey && in.Publication == nil {
			add(Item{ID: ItemDeferrableKey, Severity: Blocker, Subject: name, Detail: "the primary key is deferrable: publishing the table would make the application's own UPDATE and DELETE on the source fail; make the key NOT DEFERRABLE or leave the table out"})
		} else if !t.HasKey {
			switch {
			case t.SizeBytes > maxKeylessTableSize:
				add(Item{ID: ItemTableTooBig, Severity: Blocker, Subject: name, Detail: "a table without a key above 2 GiB is copied as one chunk and is refused"})
			default:
				add(Item{ID: ItemTablesNoKey, Severity: Acknowledge, Subject: name, Given: given[insertOnlyPrefix+name],
					Detail: "an update or delete of this table cannot be carried; declared insert-only, a later one stops the applier (acknowledge " + insertOnlyPrefix + name + ")"})
			}
		}
	}
	allowed := map[string]bool{}
	for _, e := range in.AllowedExt {
		allowed[e] = true
	}
	exts := append([]string(nil), in.Extensions...)
	sort.Strings(exts)
	for _, e := range exts {
		if !allowed[e] {
			add(Item{ID: ItemExtension, Severity: Blocker, Subject: e, Detail: "the extension is not on the closed list"})
		}
	}
	for _, k := range in.RefusedSchema {
		add(Item{ID: ItemSchemaRefused, Severity: Blocker, Subject: k, Detail: "code of the source is never run"})
	}
	if p := in.Publication; p != nil {
		if !p.Insert || !p.Update || !p.Delete || p.HasRowFilter || p.HasColumnList {
			add(Item{ID: ItemForeignPub, Severity: Blocker, Subject: p.Name, Detail: "the publication lacks insert, update or delete, or has a row filter or a column list: changes would be lost silently"})
		}
	}
	if p := in.Publication; p != nil && p.Insert && p.Update && p.Delete && !p.Truncate {
		add(Item{ID: ItemTruncateNotPub, Severity: Acknowledge, Subject: p.Name, Given: given[ItemTruncateNotPub],
			Detail: "the publication does not publish truncate: a TRUNCATE on the source is not carried and the target keeps the rows (acknowledge " + ItemTruncateNotPub + ")"})
	}
	if in.Publication == nil {
		// the transfer makes its own publication: the role needs CREATE on the database and the ownership of every selected table (else the administrator of the source
		// makes the publication and the request names it)
		var notOwned []string
		for _, t := range tabs {
			if name := t.Schema + "." + t.Name; sel[name] && t.NotOwned {
				notOwned = append(notOwned, name)
			}
		}
		if in.NoCreate || len(notOwned) > 0 {
			stmt := "CREATE PUBLICATION <name> FOR TABLE " + strings.Join(in.Selected, ", ")
			detail := "the role cannot make the publication of the transfer"
			if in.NoCreate {
				detail += ": it has no CREATE on the database"
			}
			if len(notOwned) > 0 {
				detail += ": it does not own " + strings.Join(notOwned, ", ")
			}
			add(Item{ID: ItemSourceRole, Severity: Blocker, Subject: "publication", Detail: detail + "; the administrator of the source makes the publication and the request names it (sourcePublication)", Statement: stmt})
		}
	}
	if len(in.Ledger) > 0 {
		var names []string
		for q := range in.Ledger {
			names = append(names, q)
		}
		sort.Strings(names)
		add(Item{ID: ItemLedgerRestart, Severity: Acknowledge, Given: given[ItemLedgerRestart], Subject: strings.Join(names, ", "),
			Detail: "these tables become ledger tables at the finish: the copy has no history that proves the data was not changed before (acknowledge " + ItemLedgerRestart + ")"})
	}
	if in.LargeObjects > 0 {
		it := Item{ID: ItemLargeObjects, Severity: Blocker, Detail: fmt.Sprintf("%d large objects are not carried", in.LargeObjects)}
		if given[ItemLargeObjects] {
			it.Severity, it.Given = Acknowledge, true
		}
		add(it)
	}
	if in.FreeBytes > 0 && total > in.FreeBytes {
		add(Item{ID: ItemSpace, Severity: Blocker, Detail: fmt.Sprintf("the tables are %d bytes, the data nodes have %d free", total, in.FreeBytes)})
	}
	can := true
	for _, it := range items {
		if it.Severity == Blocker || (it.Severity == Acknowledge && !it.Given) {
			can = false
		}
	}
	return Report{Digest: in.Digest(), Items: items, CanStart: can}
}

// InCluster is the cluster's side of the steps that need no server of the source: the private database and its structure.
type InCluster interface {
	CreateDatabase(ctx context.Context, name string) error
	DropDatabase(ctx context.Context, name string) error
	Exists(ctx context.Context, name string) (bool, error)
}

// InSource is the source's side: the publication and the main slot (a replication command returns C0).
type InSource interface {
	Exec(ctx context.Context, st Stmt) error
	CreateMainSlot(ctx context.Context, command string) (LSN, error)
	DropMainSlot(ctx context.Context, st []Stmt) error
}

// InRun is one incoming transfer.
type InRun struct {
	Identity Identity
	Tables   []Table
	ViaRoot  bool
	// OwnPublication is the name of a publication that the source's administrator made: the transfer takes it and does not drop it.
	OwnPublication string

	Journal Journal
	Source  InSource
	Cluster InCluster
	// C0 is the consistent point of the main slot, set by Prepare.
	C0 LSN
}

// Prepare makes the private database, then the publication and the main slot on the source. The main slot comes last: from its
// consistent point C0 on the source holds the WAL, so nothing should be made after it that can fail for a reason of ours.
func (r *InRun) Prepare(ctx context.Context) error {
	if err := r.Journal.Transition(ctx, StatePreparing, ""); err != nil {
		return err
	}
	objs, err := r.Journal.Objects(ctx)
	if err != nil {
		return err
	}
	have := map[string]Object{}
	for _, o := range objs {
		have[o.key()] = o
	}
	or := &OutRun{Journal: r.Journal}
	db, err := PrivateDatabaseName(r.Identity)
	if err != nil {
		return err
	}
	if err := or.make(ctx, have, Object{Side: "cluster", Kind: "database", Name: db, Group: -1}, func() error { return r.Cluster.CreateDatabase(ctx, db) }); err != nil {
		return err
	}
	if r.OwnPublication == "" {
		pub, err := CreateSourcePublication(r.Identity.ID, r.Tables, r.ViaRoot)
		if err != nil {
			return err
		}
		pn, _ := SourcePublicationName(r.Identity.ID)
		if err := or.make(ctx, have, Object{Side: SideSource, Kind: KindPublication, Name: pn, Group: -1}, func() error { return r.Source.Exec(ctx, pub) }); err != nil {
			return err
		}
	}
	cmd, err := CreateMainSlotCommand(r.Identity.ID)
	if err != nil {
		return err
	}
	sn, _ := SourceMainSlot(r.Identity.ID)
	if err := or.make(ctx, have, Object{Side: SideSource, Kind: KindSlot, Name: sn, Group: -1}, func() error {
		c0, err := r.Source.CreateMainSlot(ctx, cmd)
		r.C0 = c0
		return err
	}); err != nil {
		return err
	}
	return r.Journal.Transition(ctx, StateCopying, "")
}

// Teardown ends an incoming transfer. The slot goes first (it holds WAL on a server that is not ours), then the publication that the
// transfer made. An abandon drops the private database; a finish has renamed it and leaves it.
func (r *InRun) Teardown(ctx context.Context, finished bool) error {
	if !finished {
		if err := r.Journal.Transition(ctx, StateAbandoning, ""); err != nil {
			return err
		}
	}
	drop, err := DropMainSlot(r.Identity.ID)
	if err != nil {
		return err
	}
	if err := r.Source.DropMainSlot(ctx, drop); err != nil {
		return err // the slot holds WAL: nothing else is removed, and the keeper tries again
	}
	if r.OwnPublication == "" {
		st, err := DropSourcePublication(r.Identity.ID)
		if err != nil {
			return err
		}
		if err := r.Source.Exec(ctx, st); err != nil {
			return err
		}
	}
	if !finished {
		db, err := PrivateDatabaseName(r.Identity)
		if err != nil {
			return err
		}
		if err := r.Cluster.DropDatabase(ctx, db); err != nil {
			return err
		}
		return r.Journal.Transition(ctx, StateAbandoned, "")
	}
	return r.Journal.Transition(ctx, StateFinished, "")
}

// Digest is the digest of what the report depends on: the facts of the source that do not change by themselves from one reading to the next (the numbers of used
// slots and senders, the sizes, the free space and the count of large objects are left out, as OutInput.Digest leaves out its volatile numbers). A start that carries
// a digest other than the current one is refused with preflight_stale.
func (in InInput) Digest() string {
	cp := in
	cp.UsedSlots, cp.UsedSenders, cp.FreeBytes, cp.LargeObjects = 0, 0, 0, 0
	cp.Tables = append([]SourceTable(nil), in.Tables...)
	for i := range cp.Tables {
		cp.Tables[i].SizeBytes = 0
	}
	b, _ := json.Marshal(cp)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
