// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

// The checks of the preflight of an adoption (issue 59, design section 4). evaluateAdoption is a function of the facts that were read (adoptFacts) and of the
// request, nothing else: it reads no database, so that every check is tested with a fixture.

// The codes of the checks.
const (
	checkNameUnsupported    = "name_unsupported"
	checkPrivateDatabase    = "private_database"
	checkAlreadyManaged     = "already_managed"
	checkConnectionsNotOK   = "connections_not_allowed"
	checkNotHere            = "not_here_or_elsewhere"
	checkOwnerMissing       = "owner_missing"
	checkOwnerSuperuser     = "owner_superuser"
	checkLocale             = "locale"
	checkMissingOn          = "missing_on"
	checkShardPresent       = "shard_extension_present"
	checkSchemaForeign      = "schema_kingres_foreign"
	checkExtensionRefused   = "extension_refused"
	checkExtensionUnlisted  = "extension_unlisted"
	checkLedgerPresent      = "ledger_present"
	checkLedgerStale        = "ledger_stale"
	checkLedgerChainShared  = "ledger_chain_shared"
	checkLedgerVerifyFailed = "ledger_verify_failed"
	checkLedgerNeedsOptIn   = "ledger_requires_optin"
	checkLedgerIncomplete   = "ledger_incomplete"
	checkLedgerDiffers      = "ledger_differs"
	checkEventTriggerUnsafe = "event_trigger_unsafe"
	checkEventTriggerThere  = "event_trigger_present"
	checkLedgerTriggers     = "ledger_adds_event_triggers"
	checkLedgerBlocksClone  = "ledger_blocks_clone"
	checkDurabilityCustom   = "durability_custom"
	checkClusterBusy        = "cluster_busy"
	checkServerUnreachable  = "server_unreachable"
	checkSearchPathObjects  = "search_path_objects"
	checkConnections        = "connections"
	checkSize               = "size"
)

// adoptFacts is everything that the preflight read.
type adoptFacts struct {
	Name string
	// Self is this server, the leader (the primary of the map group); Order is every server, Self first.
	Self  string
	Order []string
	// Insp is what each reachable server answered; Unreachable are the servers that did not.
	Insp        map[string]DatabaseInspection
	Unreachable []string
	// Managed: the database has a row in kingres_cp.database_setting.
	Managed bool
	// Busy is the kind of an unfinished task that the adoption gives way to or that works in the same database ("" when none); MixedTarget the target of an
	// unfinished upgrade of the cluster ("" when the state is none).
	Busy        string
	MixedTarget string
	Registry    *extregistry.Registry
}

// serversWhere returns the servers of Order for which f is true, in the order of Order.
func (f adoptFacts) serversWhere(fn func(DatabaseInspection) bool) []string {
	var out []string
	for _, s := range f.Order {
		if in, ok := f.Insp[s]; ok && fn(in) {
			out = append(out, s)
		}
	}
	return out
}

// effectiveOwner is the owner that the database has when the adoption has ended: the one that the request names, else the one it has.
func (f adoptFacts) effectiveOwner(req *api.AdoptDatabaseRequest) string {
	if req != nil && req.General != nil && req.General.Owner != "" {
		return req.General.Owner
	}
	return f.Insp[f.Self].Owner
}

// durabilityOfGUC maps a value of synchronous_commit to the level of the contract; ok is false for a value that has no level (off, remote_write, ...). An empty
// value (nothing set for the database) is the default of PostgreSQL, on.
func durabilityOfGUC(v string) (level string, ok bool) {
	switch strings.ToLower(v) {
	case "local":
		return "async", true
	case "on", "":
		return "sync", true
	case "remote_apply":
		return "syncApply", true
	}
	return "", false
}

var severityRank = map[string]int{api.AdoptionRefuse: 0, api.AdoptionWarn: 1, api.AdoptionInfo: 2}

// evaluateAdoption runs the checks. req is nil for the read-only preflight (GET): the checks that depend on what is asked then describe what the choice would be.
func evaluateAdoption(f adoptFacts, req *api.AdoptDatabaseRequest) api.DatabaseAdoptionPreflight {
	var cs []api.AdoptionCheck
	add := func(code, severity, msg string, servers ...string) {
		cs = append(cs, api.AdoptionCheck{Code: code, Severity: severity, Message: msg, Servers: servers})
	}
	addObj := func(code, severity, obj, msg string, servers ...string) {
		cs = append(cs, api.AdoptionCheck{Code: code, Severity: severity, Object: obj, Message: msg, Servers: servers})
	}
	self := f.Insp[f.Self]

	// 1. what needs no connection
	if !dbNameRE.MatchString(f.Name) || protectedDB[f.Name] {
		add(checkNameUnsupported, api.AdoptionRefuse, "No operation of the control plane can handle this name (it must match ^[a-z_][a-z0-9_]{0,62}$ and not be a system database). Rename the database first: ALTER DATABASE ... RENAME TO.")
	}
	if priv := f.serversWhere(func(i DatabaseInspection) bool { return i.Exists && i.Private }); len(priv) > 0 {
		add(checkPrivateDatabase, api.AdoptionRefuse, "This is the private database of a task (an import, a clone or a transfer); it belongs to that task and is never adopted.", priv...)
	}
	if f.Managed {
		add(checkAlreadyManaged, api.AdoptionRefuse, "The database is already managed by the control plane.")
	}
	if bad := f.serversWhere(func(i DatabaseInspection) bool { return i.Exists && (!i.AllowConn || i.Template) }); len(bad) > 0 {
		add(checkConnectionsNotOK, api.AdoptionRefuse, "The database does not accept connections (datallowconn is false) or is a template: the walks of the cluster over its databases skip such a database. Allow connections first.", bad...)
	}
	if len(f.Unreachable) > 0 {
		add(checkServerUnreachable, api.AdoptionRefuse, "A server did not answer; the preflight is a statement about every server. Try again when it is back.", f.Unreachable...)
	}

	// 2. where the database exists
	existsOn := f.serversWhere(func(i DatabaseInspection) bool { return i.Exists })
	missingOn := f.serversWhere(func(i DatabaseInspection) bool { return !i.Exists })
	if !self.Exists {
		add(checkNotHere, api.AdoptionRefuse, "The database does not exist on the primary of the map group (the server that answers); a database is adopted where its data is. It is on: "+strings.Join(existsOn, ", ")+".", existsOn...)
	} else if both := f.serversWhere(func(i DatabaseInspection) bool { return i.Exists && i.UserObjects > 0 }); len(both) > 1 {
		add(checkNotHere, api.AdoptionRefuse, "The database exists with objects of its own on more than one server; two diverging copies cannot be one database. Keep one copy and drop the others first.", both...)
	}
	owner := f.effectiveOwner(req)
	var missingOwner []string
	for _, s := range f.Order {
		if in, ok := f.Insp[s]; ok && !in.Roles[owner].Exists {
			missingOwner = append(missingOwner, s)
		}
	}
	if owner != "" && len(missingOwner) > 0 {
		addObj(checkOwnerMissing, api.AdoptionRefuse, owner, "The owner role "+owner+" does not exist on every server; roles are replicated by name, so the owner must exist everywhere.", missingOwner...)
	}
	if owner != "" {
		var supers []string
		for _, s := range f.Order {
			if in, ok := f.Insp[s]; ok && in.Roles[owner].Super {
				supers = append(supers, s)
			}
		}
		if len(supers) > 0 {
			addObj(checkOwnerSuperuser, api.AdoptionWarn, owner, "The owner "+owner+" is a superuser: the operations of the control plane would run the owner's code as a superuser. Name another owner in general.owner, or acknowledge.", supers...)
		}
	}
	add(checkLocale, api.AdoptionInfo, fmt.Sprintf("Encoding %s, locale %s / %s, provider %s. Adoption creates no database, so no locale has to exist elsewhere.", self.Encoding, self.LcCollate, self.LcCtype, self.Provider))
	if len(missingOn) > 0 {
		add(checkMissingOn, api.AdoptionInfo, "The database does not exist on some servers (it was made by SQL on one). It stays so: adoption creates no database anywhere.", missingOn...)
	}

	// 3. extensions and the ledger
	if sh := f.serversWhere(func(i DatabaseInspection) bool { return i.ShardPresent }); len(sh) > 0 {
		addObj(checkShardPresent, api.AdoptionRefuse, extguard.Shard, "The sharding extension is installed: a sharding catalog (nodes, buckets, tables) cannot be taken over by writing a registry row. Use the database import.", sh...)
	}
	if fo := f.serversWhere(func(i DatabaseInspection) bool { return i.SchemaForeign }); len(fo) > 0 {
		detail := f.Insp[fo[0]].SchemaDetail
		addObj(checkSchemaForeign, api.AdoptionRefuse, "kingres", "The schema kingres, or the schema of an extension of KingresDB, cannot be trusted: "+detail+". Nothing in it was read or called.", fo...)
	}
	seen := map[string]bool{}
	for _, s := range f.Order {
		for _, e := range f.Insp[s].Extensions {
			if seen[e.Name] {
				continue
			}
			seen[e.Name] = true
			if f.Registry == nil {
				continue
			}
			if ent, refused := f.Registry.RefusedBy(e.Name); refused {
				addObj(checkExtensionRefused, api.AdoptionRefuse, e.Name, "The extension "+e.Name+" is refused by the registry ("+ent.Name+" overlaps a component of KingresDB); remove it first.", s)
				continue
			}
			if _, listed := f.Registry.Lookup(e.Name); !listed && !extguard.IsKingres(e.Name) {
				addObj(checkExtensionUnlisted, api.AdoptionWarn, e.Name, "The extension "+e.Name+" is not in the registry: it is unmanaged (not propagated to other servers, shown red in the console).", s)
			}
		}
	}
	ledgerOn := f.serversWhere(func(i DatabaseInspection) bool { return i.LedgerPresent })
	if len(ledgerOn) > 0 {
		l := f.Insp[ledgerOn[0]]
		addObj(checkLedgerPresent, api.AdoptionInfo, extguard.Ledger, "The ledger extension is installed (version "+l.LedgerVersion+"). Adoption keeps its chain and never makes a new identity; the ledger mode must be optIn.", ledgerOn...)
		if st := f.serversWhere(func(i DatabaseInspection) bool {
			return i.LedgerPresent && i.LedgerLibrary != "" && i.LedgerVersion != i.LedgerLibrary
		}); len(st) > 0 {
			addObj(checkLedgerStale, api.AdoptionRefuse, extguard.Ledger, "The installed kingres_ledger is older than the library: ALTER EXTENSION kingres_ledger UPDATE first.", st...)
		}
		if sh := f.serversWhere(func(i DatabaseInspection) bool { return len(i.ChainSharedWith) > 0 }); len(sh) > 0 {
			addObj(checkLedgerChainShared, api.AdoptionRefuse, extguard.Ledger, "The chain identity is the one of another database of this cluster ("+strings.Join(f.Insp[sh[0]].ChainSharedWith, ", ")+"): a copy kept beside its source, whose attestations would be valid in both.", sh...)
		}
		if bad := f.serversWhere(func(i DatabaseInspection) bool { return i.LedgerVerifyProblems > 0 }); len(bad) > 0 {
			addObj(checkLedgerVerifyFailed, api.AdoptionRefuse, extguard.Ledger, "kingres.ledger_verify() reports problems: a ledger that is already inconsistent is not taken in silently.", bad...)
		}
	}
	if st := f.serversWhere(func(i DatabaseInspection) bool {
		return i.LedgerPresent && i.Connected && !i.ShardPresent && !i.SchemaForeign && (i.LedgerVerifyProblems == -2 || (i.LedgerChainID == "" && i.LedgerVerifyProblems != -1))
	}); len(st) > 0 {
		addObj(checkLedgerIncomplete, api.AdoptionRefuse, extguard.Ledger, "The ledger extension is installed but it has no chain identity or no kingres.ledger_verify(): it cannot be checked, and a ledger that cannot be checked is not taken in.", st...)
	}
	// the same ledger on every server that has the database: present or absent, and one version
	{
		states := map[string][]string{}
		for _, s := range f.Order {
			if in, ok := f.Insp[s]; ok && in.Exists && in.Connected {
				k := "absent"
				if in.LedgerPresent {
					k = "version " + in.LedgerVersion
				}
				states[k] = append(states[k], s)
			}
		}
		if len(states) > 1 {
			var all []string
			var parts []string
			for k, v := range states {
				all = append(all, v...)
				parts = append(parts, k+" on "+strings.Join(v, ", "))
			}
			sort.Strings(parts)
			addObj(checkLedgerDiffers, api.AdoptionRefuse, extguard.Ledger, "The servers that have the database do not have the same ledger ("+strings.Join(parts, "; ")+"). Bring them to one state first.", all...)
		}
	}
	// event triggers that no extension owns run as the superuser that causes the event
	{
		var unsafe, there []string
		var more []string
		var first InspectedEventTrigger
		for _, s := range f.Order {
			if f.Insp[s].EventTriggersMore {
				more = append(more, s)
			}
			for _, e := range f.Insp[s].EventTriggers {
				if first.Name == "" {
					first = e
				}
				if !e.Safe {
					unsafe = append(unsafe, s)
				} else {
					there = append(there, s)
				}
			}
		}
		if len(more) > 0 {
			add(checkEventTriggerUnsafe, api.AdoptionRefuse, "The database has more than 20 event triggers that no extension owns; a list that is cut is not looked at. Drop the ones that are not needed first.", more...)
		}
		if len(unsafe) > 0 {
			add(checkEventTriggerUnsafe, api.AdoptionRefuse, "An event trigger ("+first.Name+" on "+first.Event+") is not one that can stay: it runs as the superuser that causes the event, and its function is not owned by a superuser, or is in a schema that is not an extension's and closed to other roles, or sets its own search_path. Drop the trigger or move the function first.", unsafe...)
		}
		if len(there) > 0 {
			add(checkEventTriggerThere, api.AdoptionWarn, "The database has event triggers that no extension owns ("+first.Name+" on "+first.Event+"); their functions are owned by a superuser. The control plane looks at the database and installs the ledger with event triggers switched off, but after the adoption its normal service connections do not: every later operation that runs DDL there fires them as a superuser, and a login trigger fires on every later normal service connection. Acknowledge that you trust them.", there...)
		}
	}
	wantLedger := req != nil && req.Ledger != nil && req.Ledger.Mode == "optIn"
	if len(ledgerOn) == 0 {
		addObj(checkLedgerTriggers, api.AdoptionInfo, extguard.Ledger, "Choosing the ledger (ledger.mode optIn) installs kingres_ledger: it adds event triggers (one after every DDL command, one on drop and one on table rewrite), so schema changes cost a few catalog queries per ledger table, and DROP EXTENSION is refused once a table is under ledger control. No existing table is put under ledger control by adoption; the chain starts when the extension is created.")
	}
	if len(ledgerOn) > 0 || wantLedger || req == nil {
		add(checkLedgerBlocksClone, api.AdoptionInfo, "A database that has the kingres_ledger extension cannot be cloned, cloned from a snapshot or gone back (an empty ledger included). Back the database up first if it is to be copied.")
	}
	if len(ledgerOn) > 0 && req != nil && (req.Ledger == nil || req.Ledger.Mode != "optIn") {
		addObj(checkLedgerNeedsOptIn, api.AdoptionRefuse, extguard.Ledger, "The ledger extension cannot be removed, so ledger.mode off would be a false record; ask for optIn.")
	}

	// 4. durability
	if custom := f.serversWhere(func(i DatabaseInspection) bool {
		_, ok := durabilityOfGUC(i.SyncCommit)
		return i.Exists && !ok
	}); len(custom) > 0 && !(req != nil && req.Replication != nil && req.Replication.Durability != "") {
		add(checkDurabilityCustom, api.AdoptionWarn, "synchronous_commit of the database is set to a value that is none of async, sync or syncApply ("+f.Insp[custom[0]].SyncCommit+"); name a durability in replication.durability, which is then applied.", custom...)
	}

	// 5. the user's schemas and the cluster
	if sp := f.serversWhere(func(i DatabaseInspection) bool { return len(i.SearchPathObjects) > 0 }); len(sp) > 0 {
		add(checkSearchPathObjects, api.AdoptionWarn, "The schema public holds functions, operators or types that no extension owns ("+strings.Join(f.Insp[sp[0]].SearchPathObjects, ", ")+"). A database that SQL made was not made empty by the control plane: acknowledge that you trust them.", sp...)
	}
	if f.Busy != "" {
		add(checkClusterBusy, api.AdoptionRefuse, "A task of kind "+f.Busy+" is unfinished (a failover, a change of the servers, a restore, a rebalance, an upgrade, or another task of this database); the adoption waits for it.")
	} else if f.MixedTarget != "" {
		add(checkClusterBusy, api.AdoptionRefuse, "The cluster is mixed after an upgrade to "+f.MixedTarget+"; the adoption waits until the servers run one version again.")
	}
	add(checkConnections, api.AdoptionInfo, fmt.Sprintf("%d sessions now; adoption ends none.", self.Connections))
	add(checkSize, api.AdoptionInfo, fmt.Sprintf("%d bytes on this server.", self.SizeBytes))

	sort.SliceStable(cs, func(i, j int) bool { return severityRank[cs[i].Severity] < severityRank[cs[j].Severity] })
	out := api.DatabaseAdoptionPreflight{Adoptable: true, Checks: cs}
	for _, c := range cs {
		if c.Severity == api.AdoptionRefuse {
			out.Adoptable = false
		}
	}
	out.Detected = detectedOf(f, self, existsOn, missingOn, ledgerOn)
	return out
}

func detectedOf(f adoptFacts, self DatabaseInspection, existsOn, missingOn, ledgerOn []string) api.AdoptionDetected {
	d := api.AdoptionDetected{Owner: self.Owner, Encoding: self.Encoding, LcCollate: self.LcCollate, LcCtype: self.LcCtype, LocaleProvider: self.Provider,
		Extensions: []string{}, ExistsOn: append([]string{}, existsOn...), MissingOn: append([]string{}, missingOn...)}
	if lv, ok := durabilityOfGUC(self.SyncCommit); ok {
		d.Durability = &lv
	}
	for _, e := range self.Extensions {
		d.Extensions = append(d.Extensions, e.Name+" "+e.Version)
	}
	if len(ledgerOn) > 0 {
		l := f.Insp[ledgerOn[0]]
		d.Ledger.Present = true
		v := l.LedgerVersion
		d.Ledger.Version = &v
		if l.LedgerChainID != "" {
			id := l.LedgerChainID
			d.Ledger.ChainID = &id
		}
	}
	return d
}

// refusals returns the checks that refuse.
func refusals(p api.DatabaseAdoptionPreflight) []api.AdoptionCheck {
	var out []api.AdoptionCheck
	for _, c := range p.Checks {
		if c.Severity == api.AdoptionRefuse {
			out = append(out, c)
		}
	}
	return out
}

// unacknowledged returns the codes of the warnings that the request does not list in acknowledge.
func unacknowledged(p api.DatabaseAdoptionPreflight, ack []string) []string {
	have := map[string]bool{}
	for _, a := range ack {
		have[a] = true
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range p.Checks {
		if c.Severity == api.AdoptionWarn && !have[c.Code] && !seen[c.Code] {
			seen[c.Code] = true
			out = append(out, c.Code)
		}
	}
	return out
}
