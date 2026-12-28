// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The read side of extension management (phase 15, contract 0.35.0): the registry, the extensions of a database, the catalogue of switches, the plan of a
// switch and the feature set. All of it is read-only. The registry is embedded; the state is read live from every server through extReader.

// ownExtensions are the extensions of KingresDB itself: listed in a database, never switched by the registry.
var ownExtensions = map[string]bool{"kingres_shard": true, "kingres_ledger": true, "kingres_columnar": true, "kingres_timepart": true, "kingres_sketch": true}

// Codes of SwitchBlocker.
const (
	blkNotListed     = "extensionNotListed"
	blkRefused       = "extensionRefused"
	blkFeatureInUse  = "featureInUse"
	blkFeatureLocked = "featureLocked"
	blkLibrary       = "libraryNotPreloaded"
	blkPackage       = "packageMissing"
	blkNotBundled    = "notBundled"
	blkFilesMissing  = "filesMissing"
	blkFilesDiffer   = "filesDiffer"
	blkVersionDiffer = "versionDiffers"
	blkRequirement   = "requirementMissing"
	blkDependents    = "hasDependents"
	blkInstalled     = "alreadyInstalled"
	blkNotInstalled  = "notInstalled"
	blkUnreachable   = "serverUnreachable"
	// blkWorkerSlots: a server would run too few background worker slots for the list (the refusal of the check, 409 preload_worker_slots).
	blkWorkerSlots = "preloadWorkerSlots"
	blkNotChecked  = "notChecked"
	// blkUnsupported: the database cannot take a cluster-wide install of an extension (sharding is off in it, or the sharding extension is too old).
	blkUnsupported = "unsupportedHere"
)

// SQLSTATEs of the sharding extension that a blocker corresponds to.
const (
	ke001 = "KE001"
	ke002 = "KE002"
	ke003 = "KE003"
	ke004 = "KE004"
	ke006 = "KE006"
	ke007 = "KE007"
	ke008 = "KE008"
)

func (o *Ops) registry() *extregistry.Registry {
	if o.ExtRegistry != nil {
		return o.ExtRegistry
	}
	return extregistry.Default()
}

func strp(s string) *string { return &s }

func nzs(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func toAPIEntry(e extregistry.Entry) api.ExtensionCatalogEntry {
	out := api.ExtensionCatalogEntry{
		Name: e.Name, Summary: e.Summary, Description: e.Description, ExtensionConflicts: otherConflicts(e), Status: apiStatus(e.Status), Classes: nzs(e.Classes), Placement: e.Placement,
		Versions: []api.ExtensionVersions{}, PreloadLibraries: nzs(e.Preload), NeedsPreload: e.NeedsPreload, Requires: nzs(e.Requires),
		Locks: nzs(e.Locks), NeedsFree: nzs(e.NeedsFree), Limits: nzs(e.Limits), TrustedOK: e.TrustedOK, Network: e.Network, Bundled: e.Bundled,
		Compatibility: compat(e),
	}
	if e.Reason != "" {
		out.Reason = strp(e.Reason)
	}
	if e.SQLState != "" {
		out.SQLState = strp(e.SQLState)
	}
	if e.Overlaps != "" {
		out.Overlaps = strp(e.Overlaps)
	}
	if e.Schema != "" {
		out.Schema = strp(e.Schema)
	}
	if e.TestedVersion != "" {
		out.TestedVersion = strp(e.TestedVersion)
	}
	if e.Package != "" {
		out.Package = strp(e.Package)
	}
	if e.UntrustedLanguage {
		out.UntrustedLanguage = true
	}
	if id := e.NeedsLanguageConfirmation(); id != "" {
		out.UntrustedLanguageText = strp(id)
	}
	if len(e.Preload) > 0 {
		r := e.PreloadRank
		out.PreloadRank = &r
	}
	for _, v := range e.Versions {
		out.Versions = append(out.Versions, api.ExtensionVersions{Major: v.Major, Versions: nzs(v.Versions), DefaultVersion: v.Default})
	}
	return out
}

// apiStatus maps the status of the file (local-only) to the enum of the contract (localOnly).
func apiStatus(s string) string {
	if s == extregistry.StatusLocalOnly {
		return "localOnly"
	}
	return s
}

// otherConflicts are the lines of the registry that name another extension (never nil: the contract always has the list).
func otherConflicts(e extregistry.Entry) []api.OtherExtensionConflict {
	out := []api.OtherExtensionConflict{}
	for _, c := range e.ExtensionConflicts {
		out = append(out, api.OtherExtensionConflict{Name: c.Name, Text: c.Text})
	}
	return out
}

func compat(e extregistry.Entry) api.ExtensionCompatibility {
	c := api.ExtensionCompatibility{Colour: e.Colour(), Limits: nzs(e.Limits), Conflicts: []api.ExtensionConflict{}}
	for _, x := range e.Conflicts {
		c.Conflicts = append(c.Conflicts, api.ExtensionConflict{Feature: x.Feature, Text: x.Text})
	}
	return c
}

// ExtensionCatalog is listExtensionCatalog.
func (o *Ops) ExtensionCatalog() api.ExtensionCatalog {
	r := o.registry()
	out := api.ExtensionCatalog{Revision: r.Revision(), Items: []api.ExtensionCatalogEntry{}}
	for _, e := range r.Entries() {
		out.Items = append(out.Items, toAPIEntry(e))
	}
	return out
}

// ExtensionCatalogEntry is getExtensionCatalogEntry.
func (o *Ops) ExtensionCatalogEntry(name string) (api.ExtensionCatalogEntry, error) {
	e, ok := o.registry().Lookup(name)
	if !ok {
		return api.ExtensionCatalogEntry{}, problem.New(problem.NotFound, fmt.Sprintf("The registry has no extension %q.", name))
	}
	return toAPIEntry(e), nil
}

// ---------------------------------------------------------------- reading the servers

// gathered is the state of every server for one database.
type gathered struct {
	states  []extServerState // this server first, then the others by id
	missing []api.MissingServer
}

func (g gathered) reachable() []extServerState {
	var out []extServerState
	for _, s := range g.states {
		if s.Reachable {
			out = append(out, s)
		}
	}
	return out
}

func missingReason(err error) string {
	var ae *peerclient.APIError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &ae):
		return "refused"
	case errors.Is(err, peerclient.ErrUnreachable):
		return "unreachable"
	}
	return "unreachable"
}

// gather reads this server and every other server. A server that cannot be read is listed as missing, never skipped silently.
func (o *Ops) gather(ctx context.Context, db string, paths []string) gathered {
	servers := []string{o.ServerHost}
	for _, s := range o.others(ctx) {
		servers = append(servers, s.ID)
	}
	sort.Strings(servers[1:])
	var g gathered
	release, ok := o.extSlot(ctx)
	defer release()
	if !ok { // the request ended while it waited for its turn
		for _, s := range servers {
			g.states = append(g.states, extServerState{Server: s})
			g.missing = append(g.missing, api.MissingServer{ServerID: s, Reason: "timeout"})
		}
		return g
	}
	rd := o.extReaderOrDefault()
	skip := unreadOf(ctx)
	for _, s := range servers {
		if skip.has(s) {
			g.states = append(g.states, extServerState{Server: s})
			g.missing = append(g.missing, api.MissingServer{ServerID: s, Reason: "unreachable"})
			continue
		}
		call, cancel := callContext(ctx)
		st, err := rd.ServerState(call, s, db, paths)
		cancel()
		if err != nil {
			skip.note(s, err)
			g.states = append(g.states, extServerState{Server: s})
			g.missing = append(g.missing, api.MissingServer{ServerID: s, Reason: missingReason(err)})
			continue
		}
		st.Server, st.Reachable = s, true
		g.states = append(g.states, st)
	}
	return g
}

// extSlot is the turn of a read of the servers: at most two reads of the catalogue, the plan, the feature set or the alerts run at once, because each of them
// asks every server (and may hash files). The release function is always safe to call; ok is false when the request ended before its turn.
func (o *Ops) extSlot(ctx context.Context) (release func(), ok bool) {
	o.extSemOnce.Do(func() { o.extSem = make(chan struct{}, 2) })
	select {
	case o.extSem <- struct{}{}:
		return func() { <-o.extSem }, true
	case <-ctx.Done():
		return func() {}, false
	}
}

// featureUseAll reads the use of the features on every server of g and puts it together: a feature is in use when any server uses it, with the largest count
// of a server (the catalogues of the sharding extension are the same everywhere) and the names of all, at most 20. A server that cannot be read is an error, and
// a feature that any server cannot say is not known: nothing is taken for free that was not seen.
func (o *Ops) featureUseAll(ctx context.Context, db string, g gathered) (map[string]featureUse, error) {
	rd := o.extReaderOrDefault()
	out := map[string]featureUse{}
	for _, ft := range extregistry.Features {
		out[ft] = featureUse{Known: true}
	}
	unknown := map[string]bool{}
	for _, s := range g.states {
		if !s.Reachable {
			return nil, fmt.Errorf("server %s cannot be read", s.Server)
		}
		fu, err := rd.FeatureUse(ctx, s.Server, db)
		if err != nil {
			return nil, err
		}
		for ft, u := range fu {
			if !u.Known {
				unknown[ft] = true
				continue
			}
			cur := out[ft]
			cur.Count = max(cur.Count, u.Count)
			cur.Objects = mergeNames(cur.Objects, u.Objects, 20)
			out[ft] = cur
		}
	}
	for ft := range unknown {
		out[ft] = featureUse{}
	}
	return out, nil
}

// mergeNames joins two lists of names without duplicates, sorted, at most n.
func mergeNames(a, b []string, n int) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range append(append([]string(nil), a...), b...) {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return firstN(out, n)
}

// dependentsAll reads the dependents of an extension on every server of g and puts them together (the count is the largest of a server; a name that only some
// servers have names the first of them). A server that cannot be read is an error.
func (o *Ops) dependentsAll(ctx context.Context, db, name string, g gathered) (int, []api.ExtensionDependent, error) {
	rd := o.extReaderOrDefault()
	total := 0
	where := map[string][]string{}
	kinds := map[string]string{}
	var servers []string
	for _, s := range g.states {
		if !s.Reachable {
			return 0, nil, fmt.Errorf("server %s cannot be read", s.Server)
		}
		servers = append(servers, s.Server)
		n, items, err := rd.Dependents(ctx, s.Server, db, name)
		if err != nil {
			return 0, nil, err
		}
		total = max(total, n)
		for _, d := range items {
			where[d.Name] = append(where[d.Name], s.Server)
			kinds[d.Name] = d.Kind
		}
	}
	names := make([]string, 0, len(where))
	for n := range where {
		names = append(names, n)
	}
	sort.Strings(names)
	out := []api.ExtensionDependent{}
	for _, n := range firstN(names, 50) {
		d := api.ExtensionDependent{Kind: kinds[n], Name: n}
		if len(where[n]) < len(servers) {
			d.ServerID = strp(where[n][0])
		}
		out = append(out, d)
	}
	return max(total, len(names)), out, nil
}

// allPaths are the files of every bundled entry of the registry (for every major: the server's own major decides which are checked).
func (o *Ops) allPaths() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range o.registry().Entries() {
		for _, f := range e.Files {
			if !seen[f.Path] {
				seen[f.Path] = true
				out = append(out, f.Path)
			}
		}
	}
	sort.Strings(out)
	return out
}

// checkDatabase answers 404 for a database that does not exist or that kingresd does not manage the way the operations need.
func (o *Ops) checkDatabase(ctx context.Context, db string) error {
	if !dbNameRE.MatchString(db) || protectedDB[db] {
		return problem.New(problem.NotFound, "No such database.")
	}
	if o.extDatabaseExistsOverride != nil {
		return o.extDatabaseExistsOverride(ctx, db)
	}
	err := o.asService(ctx, sysdb.Database, func(tx pgx.Tx) error {
		ok, err := dbExists(ctx, tx, db)
		if err != nil {
			return err
		}
		if !ok {
			return problem.New(problem.NotFound, fmt.Sprintf("Database %q does not exist.", db))
		}
		return nil
	})
	return wrap(err)
}

// ---------------------------------------------------------------- the extensions of a database

// digestStateOf is the state of the files of an entry on one server.
func digestStateOf(e extregistry.Entry, st extServerState) string {
	switch {
	case !st.Reachable || (len(e.FilesForPlatform(st.Major, st.platform())) > 0 && st.DigestsErr != ""):
		return "unknown"
	}
	s, _ := e.CheckFilesPlatform(st.Major, st.platform(), st.Digests)
	return s
}

// ListDatabaseExtensions is listDatabaseExtensions.
func (o *Ops) ListDatabaseExtensions(ctx context.Context, db string) (api.DatabaseExtensionList, error) {
	out := api.DatabaseExtensionList{Items: []api.DatabaseExtension{}}
	if err := o.checkDatabase(ctx, db); err != nil {
		return out, err
	}
	g := o.gather(ctx, db, nil)
	out.Partial, out.MissingServers = len(g.missing) > 0, g.missing
	major := majorOf(g.states)
	names := map[string]bool{}
	for _, s := range g.reachable() {
		for n := range s.Installed {
			names[n] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)
	reg := o.registry()
	for _, n := range sorted {
		d := api.DatabaseExtension{Name: n, Nodes: []api.DatabaseExtensionNode{}}
		versions, schemas := map[string]bool{}, map[string]bool{}
		missingSomewhere := false
		e, listed := reg.Lookup(n)
		mapOnly := listed && e.Placement == extregistry.PlacementMapGroup
		mapServer, mapErr := "", error(nil)
		if mapOnly {
			mapServer, mapErr = o.mapGroupServer(ctx, servers(g))
			if mapErr != nil {
				missingSomewhere = true // not known where the extension must be: never "managed"
			}
		}
		for _, s := range g.states {
			node := api.DatabaseExtensionNode{ServerID: s.Server}
			if in, ok := s.Installed[n]; s.Reachable && ok {
				node.Version, node.Schema = strp(in.Version), strp(in.Schema)
				versions[in.Version], schemas[in.Schema] = true, true
			} else if s.Reachable && (!mapOnly || s.Server == mapServer) {
				// an extension of the placement map group is on the primary of the map group only: another server without it is not a partial install,
				// the primary without it is
				missingSomewhere = true
			}
			d.Nodes = append(d.Nodes, node)
		}
		if len(versions) == 1 {
			for v := range versions {
				d.Version = strp(v)
			}
		}
		if len(schemas) == 1 {
			for v := range schemas {
				d.Schema = strp(v)
			}
		}
		switch {
		case len(versions) > 1 || len(schemas) > 1 || missingSomewhere:
			d.State = "partial"
		case listed || ownExtensions[n]:
			d.State = "managed"
		default:
			d.State = "unmanaged"
		}
		if listed && e.Installable() {
			if v, ok := e.VersionsFor(major); ok {
				d.TargetVersion = strp(v.Default)
				d.UpdateAvailable = d.Version != nil && compareVersions(v.Default, *d.Version) > 0
			}
		}
		if !listed && ownExtensions[n] {
			// an extension of KingresDB follows the package: the target is the default version of the newest package on a reachable server, and an update is
			// available when a server has it at a lower version (issue 90)
			if t := ownTargetVersion(g, n); t != "" {
				d.TargetVersion = strp(t)
				// a rolling upgrade (a server that has the extension offers another version) cannot be updated to the target: no update is offered
				_, _, skew := ownVersionSkew(g, n, t)
				for _, s := range g.reachable() {
					if in, ok := s.Installed[n]; ok && !skew && compareVersions(t, in.Version) > 0 {
						d.UpdateAvailable = true
					}
				}
			}
		}
		out.Items = append(out.Items, d)
	}
	return out, nil
}

// ownVersionSkew finds a reachable server that has the extension installed but offers a default version other than the target (a rolling upgrade: the servers
// run different packages). It returns the server and the version it offers ("" when it has no package).
func ownVersionSkew(g gathered, name, target string) (server, offered string, skew bool) {
	for _, s := range g.reachable() {
		if _, ok := s.Installed[name]; ok && s.Available[name] != target {
			return s.Server, s.Available[name], true
		}
	}
	return "", "", false
}

// ownTargetVersion is the highest default version of an extension of KingresDB among the reachable servers ("" when none has the package).
func ownTargetVersion(g gathered, name string) string {
	best := ""
	for _, s := range g.reachable() {
		if v := s.Available[name]; v != "" && (best == "" || compareVersions(v, best) > 0) {
			best = v
		}
	}
	return best
}

// ---------------------------------------------------------------- the files of every server

// GetExtensionPackages is getExtensionPackages.
func (o *Ops) GetExtensionPackages(ctx context.Context) api.ExtensionPackages {
	out := api.ExtensionPackages{Items: []api.ExtensionPackageServer{}}
	g := o.gather(ctx, "postgres", o.allPaths())
	out.Partial, out.MissingServers = len(g.missing) > 0, g.missing
	for _, st := range g.reachable() {
		ps := api.ExtensionPackageServer{ServerID: st.Server, Extensions: []api.ExtensionPackageFiles{}}
		for _, e := range o.registry().Entries() {
			if !e.Installable() {
				continue
			}
			f := api.ExtensionPackageFiles{Name: e.Name}
			if v, ok := st.Available[e.Name]; ok {
				f.Version = strp(v)
			}
			f.DigestState = digestStateOf(e, st)
			// libraryPresent: the registry knows the library file of an entry that lists a .so; for an entry without one the answer is null (no library, or not known).
			for _, fl := range e.FilesForPlatform(st.Major, st.platform()) {
				if strings.HasSuffix(fl.Path, ".so") && st.DigestsErr == "" {
					present := st.Digests[fl.Path] != ""
					f.LibraryPresent = &present
					if present {
						f.LibraryDigest = strp(st.Digests[fl.Path])
					}
				}
			}
			if files := e.FilesForPlatform(st.Major, st.platform()); len(files) > 0 {
				state := f.DigestState
				if state == "match" || state == "mismatch" || state == "missing" {
					m := state == "match"
					f.Matches = &m
				}
			}
			ps.Extensions = append(ps.Extensions, f)
		}
		out.Items = append(out.Items, ps)
	}
	return out
}

// ---------------------------------------------------------------- the switches

func mkBlocker(code, reason, remedy, sqlstate, basis string, objects ...string) api.SwitchBlocker {
	b := api.SwitchBlocker{Code: code, Reason: reason, Remedy: remedy, Count: len(objects), Objects: objects, Basis: basis}
	if b.Objects == nil {
		b.Objects = []string{}
	}
	if sqlstate != "" {
		b.SQLState = strp(sqlstate)
	}
	return b
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// switchFacts is everything the decision about one switch needs; the decision itself (onBlockers, offBlockers) is a function of it.
type switchFacts struct {
	g            gathered
	major        int
	features     map[string]featureUse
	featuresKnow bool
	// dependents of the extension in the database (for turning off).
	dependents      int
	dependentObject []string
	// db is the database of the switch. noInstall says that it cannot take a cluster-wide install (the install, update and removal of an extension are made through the
	// sharding extension of the database: with sharding off there is none), installErr that this could not be read.
	db         string
	noInstall  bool
	installErr error
	// featuresErr and dependentsErr say that the use of the features or the dependents could not be read on every server: nothing is allowed on that evidence.
	featuresErr, dependentsErr error
	version                    string // the requested version, "" for the default
	schema                     string // the requested schema, "" for the default
	// updating says that the request is an update of the extension: an extension that is on some servers only is no obstacle to it and is not completed by it.
	updating bool
}

// extSpread is where an installed extension is: the servers that have it, the servers that lack it (not counted for an extension that lives on the primary of
// the placement map group only), and the versions and schemas that the servers that have it show.
type extSpread struct {
	have, lack, versions, schemas []string
}

// complete says that the extension is on every server that must have it.
func (x extSpread) complete() bool { return len(x.have) > 0 && len(x.lack) == 0 }

// partial says that the extension exists on some server and must still be made on another (an extension that was made with SQL on one server, for example by
// pg_restore): the install completes it.
func (x extSpread) partial() bool { return len(x.have) > 0 && len(x.lack) > 0 }

// consistent says that the servers that have it agree on the version and the schema.
func (x extSpread) consistent() bool { return len(x.versions) <= 1 && len(x.schemas) <= 1 }

func spreadOf(g gathered, name string, e extregistry.Entry, listed bool) extSpread {
	var x extSpread
	vs, ss := map[string]bool{}, map[string]bool{}
	mapOnly := listed && e.Placement == extregistry.PlacementMapGroup
	for _, s := range g.reachable() {
		if in, ok := s.Installed[name]; ok {
			x.have = append(x.have, s.Server)
			vs[in.Version], ss[in.Schema] = true, true
		} else if !mapOnly {
			x.lack = append(x.lack, s.Server)
		}
	}
	for v := range vs {
		x.versions = append(x.versions, v)
	}
	for v := range ss {
		x.schemas = append(x.schemas, v)
	}
	sort.Strings(x.versions)
	sort.Strings(x.schemas)
	return x
}

// ownRemedy says how an extension of KingresDB that is missing on some server is made there.
func ownRemedy(name string, sp extSpread) string {
	if name == "kingres_shard" && sp.partial() {
		return "Repeat the sharding setting of the database (updateDatabase with sharding.enabled true): it makes the extension on the servers that lack it."
	}
	return "Use the operation of its feature."
}

// partialBlockers says why an extension that exists on some servers cannot be completed: the servers that have it must agree on the version and the schema, the
// version must be one that the registry lists for this major, and a version or schema that the request names must be the existing one (a change is an update).
func partialBlockers(name string, e extregistry.Entry, listed bool, f switchFacts, sp extSpread) []api.SwitchBlocker {
	var out []api.SwitchBlocker
	if len(sp.versions) > 1 {
		out = append(out, mkBlocker(blkVersionDiffer, fmt.Sprintf("The servers that have %s have it at different versions: %s. The install would not know which one to follow.", name, strings.Join(sp.versions, ", ")),
			"Bring the extension to one version on those servers (update it there), then install again.", ke003, "servers", sp.have...))
	}
	if len(sp.schemas) > 1 {
		out = append(out, mkBlocker(blkVersionDiffer, fmt.Sprintf("The servers that have %s have it in different schemas: %s.", name, strings.Join(sp.schemas, ", ")),
			"Make the extension the same on those servers, then install again.", ke003, "servers", sp.have...))
	}
	if !sp.consistent() {
		return out
	}
	v, sch := sp.versions[0], sp.schemas[0]
	if listed && e.Installable() && !e.HasVersion(f.major, v) {
		out = append(out, mkBlocker(blkNotListed, fmt.Sprintf("%s exists at version %s on %s, and that version is not tested for PostgreSQL %d.", name, v, strings.Join(sp.have, ", "), f.major),
			"Update or remove the extension there to a version the registry lists, then install again.", ke001, "registry"))
	}
	if f.version != "" && f.version != v {
		out = append(out, mkBlocker(blkVersionDiffer, fmt.Sprintf("%s exists at version %s on %s and the request names %s.", name, v, strings.Join(sp.have, ", "), f.version),
			"Install without a version to make the extension the same everywhere, then update it.", ke003, "servers", sp.have...))
	}
	if f.schema != "" && f.schema != sch {
		out = append(out, mkBlocker(blkVersionDiffer, fmt.Sprintf("%s exists in schema %s on %s and the request names %s.", name, sch, strings.Join(sp.have, ", "), f.schema),
			"Install without a schema to make the extension the same everywhere.", ke003, "servers", sp.have...))
	}
	return out
}

// installedAnywhere: the extension is installed in the database on at least one reachable server.
func installedAnywhere(g gathered, name string) bool {
	for _, s := range g.reachable() {
		if _, ok := s.Installed[name]; ok {
			return true
		}
	}
	return false
}

// onBlockers lists what keeps an extension from being switched on now. The order is the order of the design: the registry first, then the packages, the
// server requirements and the features. A refused extension has no other blocker: nothing else matters. The escape hatch lets an unlisted extension
// through the registry check and nothing else; it never lets a refused one through.
func (o *Ops) onBlockers(name string, e extregistry.Entry, listed bool, f switchFacts) []api.SwitchBlocker {
	var out []api.SwitchBlocker
	if !listed && ownExtensions[name] {
		// an extension of KingresDB is made with the feature it belongs to (sharding, the ledger, ...), never by a switch; it is not in the registry
		sp := spreadOf(f.g, name, e, listed)
		if sp.complete() {
			return []api.SwitchBlocker{mkBlocker(blkInstalled, "The extension is installed in this database on every server.", "Nothing to do.", "", "servers", sp.have...)}
		}
		return []api.SwitchBlocker{mkBlocker(blkRefused, name+" is a part of KingresDB and is not switched here.", ownRemedy(name, sp), ke002, "registry")}
	}
	if !listed {
		if r, ok := o.registry().RefusedBy(name); ok {
			return []api.SwitchBlocker{mkBlocker(blkRefused, fmt.Sprintf("%s belongs to the refused extension %s: %s", name, r.Name, r.Reason), "It cannot be switched on: it duplicates a function of KingresDB.", ke002, "registry")}
		}
	}
	switch {
	case !listed && o.ExtAllowUnlisted:
		// accepted as unsupported: no registry facts exist, so only the generic server checks below do not apply either
	case !listed:
		return []api.SwitchBlocker{mkBlocker(blkNotListed, fmt.Sprintf("The extension %s is not in the registry of supported extensions.", name),
			"Ask an administrator to have it reviewed and added to the registry.", ke001, "registry")}
	case e.Status == extregistry.StatusRefused:
		return []api.SwitchBlocker{mkBlocker(blkRefused, e.Reason, "It cannot be switched on: it duplicates a function of KingresDB.", ke002, "registry")}
	}
	if len(f.g.missing) > 0 {
		ids := make([]string, 0, len(f.g.missing))
		for _, m := range f.g.missing {
			ids = append(ids, m.ServerID)
		}
		out = append(out, mkBlocker(blkUnreachable, "A server could not be read, so nothing is known about its files.", "Bring the server back, then try again.", ke004, "servers", ids...))
	}
	if f.featuresErr != nil {
		out = append(out, mkBlocker(blkNotChecked, "The use of the features of this database could not be read on every server, so nothing is known about what the extension needs free.", "Bring every server back, then try again.", ke004, "servers"))
	}
	out = append(out, installBlockers(f)...)
	sp := spreadOf(f.g, name, e, listed)
	switch {
	case sp.complete():
		out = append(out, mkBlocker(blkInstalled, "The extension is installed in this database on every server.", "Nothing to do.", "", "servers", sp.have...))
	case sp.partial() && !f.updating:
		// installed on some servers only (made with SQL, for example by pg_restore): the install makes it on the others and keeps the one that exists, when
		// the servers that have it agree and it is what the install would make
		out = append(out, partialBlockers(name, e, listed, f, sp)...)
	}
	if !listed {
		return out
	}
	if !e.Bundled {
		out = append(out, mkBlocker(blkNotBundled, fmt.Sprintf("The extension %s is not built into this package of KingresDB.", name),
			"Only tested versions ship inside the package; use a package that contains it.", ke001, "registry"))
	}
	if f.version != "" && !e.HasVersion(f.major, f.version) {
		out = append(out, mkBlocker(blkNotListed, fmt.Sprintf("Version %s of %s is not tested for PostgreSQL %d.", f.version, name, f.major), "Choose a version the registry lists.", ke001, "registry"))
	}
	if !e.Bundled {
		return out // the packages cannot be checked for what does not ship
	}
	var missingPkg, filesMissing, filesDiffer, noLib []string
	versions := map[string]bool{}
	for _, s := range f.g.reachable() {
		switch v, ok := s.Available[name]; {
		case !ok:
			missingPkg = append(missingPkg, s.Server)
		default:
			versions[v] = true
		}
		switch digestStateOf(e, s) {
		case extregistry.DigestMissing:
			filesMissing = append(filesMissing, s.Server)
		case extregistry.DigestMismatch:
			filesDiffer = append(filesDiffer, s.Server)
		}
		if e.NeedsPreload {
			for _, l := range e.Preload {
				if !hasLib(s.Preload, l) {
					noLib = append(noLib, s.Server+" ("+l+")")
				}
			}
		}
	}
	// The settings that the extension needs, on every server where its libraries are loaded (where they are not, the blocker above says it).
	var badSettings, wrongDB []string
	why, whyDB := "", ""
	for _, s := range f.g.reachable() {
		loaded := true
		for _, l := range e.Preload {
			loaded = loaded && hasLib(s.Preload, l)
		}
		if !loaded {
			continue
		}
		for _, rs := range e.Settings {
			// A setting that names a database must name the database that the extension is switched on in: it works in that one only.
			if have, ok := s.Settings[rs.Name]; ok && rs.DatabaseName && f.db != "" && have != f.db {
				wrongDB = append(wrongDB, fmt.Sprintf("%s: %s is %q, not %q", s.Server, rs.Name, have, f.db))
				if whyDB == "" {
					whyDB = rs.Why
				}
				continue
			}
			if have, ok := s.Settings[rs.Name]; !ok || !rs.Holds(have) {
				badSettings = append(badSettings, fmt.Sprintf("%s: %s must be %s (is %q)", s.Server, rs.Name, rs.Want(), have))
				if why == "" {
					why = rs.Why
				}
			}
		}
	}
	if len(badSettings) > 0 {
		out = append(out, mkBlocker(blkRequirement, "A setting that the extension needs does not have the required value. "+why, settingRemedy, ke004, "servers", badSettings...))
	}
	if len(wrongDB) > 0 {
		out = append(out, mkBlocker(blkRequirement, fmt.Sprintf("The extension works in one database, the one that its setting names, and that is not %s. %s", f.db, whyDB),
			fmt.Sprintf("Set the setting to %s for the cluster on the Configuration page (the cluster level), restart the servers that wait for it, then try again; to use the extension in another database, name that database instead.", f.db), ke004, "servers", wrongDB...))
	}
	if len(missingPkg) > 0 {
		out = append(out, mkBlocker(blkPackage, name+" is not in the package of a server"+inPackage(e)+".", "Install the KingresDB package that contains the extension on that server.", ke004, "servers", missingPkg...))
	}
	if len(filesMissing) > 0 {
		out = append(out, mkBlocker(blkFilesMissing, "A bundled file of the extension is missing on a server.", "Reinstall the KingresDB package on that server.", ke004, "servers", filesMissing...))
	}
	if len(filesDiffer) > 0 {
		out = append(out, mkBlocker(blkFilesDiffer, "A bundled file of the extension does not have the digest of the registry on a server.", "Reinstall the KingresDB package on that server; do not edit the files.", ke003, "servers", filesDiffer...))
	}
	if len(versions) > 1 {
		vs := make([]string, 0, len(versions))
		for v := range versions {
			vs = append(vs, v)
		}
		sort.Strings(vs)
		out = append(out, mkBlocker(blkVersionDiffer, "The servers have different versions of the extension: "+strings.Join(vs, ", ")+".", "Finish the package upgrade on every server.", ke003, "servers", vs...))
	}
	if len(noLib) > 0 {
		out = append(out, mkBlocker(blkLibrary, "A library the extension needs is not loaded on a server.", libraryRemedy(e), ke004, "servers", noLib...))
	}
	for _, r := range e.Requires {
		if !installedAnywhere(f.g, r) {
			out = append(out, mkBlocker(blkRequirement, "The extension needs "+r+" first.", "Switch "+r+" on first.", ke004, "registry", r))
		}
	}
	for _, ft := range e.NeedsFree {
		if u, ok := f.features[ft]; ok && u.Known && u.Count > 0 {
			out = append(out, mkBlocker(blkFeatureInUse, fmt.Sprintf("This database uses the feature %s (%d objects).", ft, u.Count), featureRemedy(ft), ke006, "catalogues", firstN(u.Objects, 20)...))
		}
	}
	// A feature that another installed extension locks cannot be needed free of use: switching on is refused when the extension itself needs it unlocked.
	for _, locker := range lockedBy(o.registry(), f.g) {
		for _, ft := range e.NeedsFree {
			if locker.features[ft] {
				out = append(out, mkBlocker(blkFeatureLocked, fmt.Sprintf("The feature %s is locked in this database by %s.", ft, locker.name), "Switch "+locker.name+" off first.", ke007, "registry", locker.name))
			}
		}
	}
	return out
}

func hasLib(list []string, l string) bool {
	for _, x := range list {
		if x == l {
			return true
		}
	}
	return false
}

func featureRemedy(ft string) string {
	switch ft {
	case extregistry.FeatureSharding:
		return "Undistribute the tables and distributed schemas first."
	case extregistry.FeatureMoves:
		return "Wait for the bucket moves to finish."
	case extregistry.FeatureTimepart:
		return "Turn the time partition policies off."
	case extregistry.FeatureColumnar:
		return "Convert the columnar tables back to heap tables."
	case extregistry.FeatureLedger:
		return "Remove the ledger from the tables."
	}
	return "Turn the setting off."
}

type locker struct {
	name     string
	features map[string]bool
}

// lockedBy returns the installed extensions of the registry that lock features, derived from the registry's locks (the sharding extension's table
// kingres.extension_registry says the same once it exists).
func lockedBy(r *extregistry.Registry, g gathered) []locker {
	var out []locker
	for _, e := range r.Entries() {
		if len(e.Locks) == 0 || !installedAnywhere(g, e.Name) {
			continue
		}
		l := locker{name: e.Name, features: map[string]bool{}}
		for _, f := range e.Locks {
			l.features[f] = true
		}
		out = append(out, l)
	}
	return out
}

// offBlockers lists what keeps an extension from being switched off now.
func (o *Ops) offBlockers(name string, f switchFacts) []api.SwitchBlocker {
	if !installedAnywhere(f.g, name) {
		return []api.SwitchBlocker{mkBlocker(blkNotInstalled, "The extension is not installed in this database.", "Nothing to do.", "", "servers")}
	}
	if ownExtensions[name] {
		return []api.SwitchBlocker{mkBlocker(blkRefused, name+" is a part of KingresDB and is not switched here.", ownRemedy(name, spreadOf(f.g, name, extregistry.Entry{}, false)), ke002, "registry")}
	}
	var out []api.SwitchBlocker
	if len(f.g.missing) > 0 {
		ids := make([]string, 0, len(f.g.missing))
		for _, m := range f.g.missing {
			ids = append(ids, m.ServerID)
		}
		out = append(out, mkBlocker(blkUnreachable, "A server could not be read, so its dependents are not known.", "Bring the server back, then try again.", ke004, "servers", ids...))
	}
	if f.dependentsErr != nil {
		out = append(out, mkBlocker(blkNotChecked, "The dependents of the extension could not be read on every server, so it is not known whether it can be removed.", "Bring every server back, then try again.", ke004, "servers"))
	}
	out = append(out, installBlockers(f)...)
	if f.dependents > 0 {
		b := mkBlocker(blkDependents, fmt.Sprintf("The extension is used by %d objects.", f.dependents), "Drop or change the objects that use it; there is no cascade.", ke008, "catalogues", firstN(f.dependentObject, 50)...)
		b.Count = f.dependents
		out = append(out, b)
	}
	return out
}

// settingRemedy is the procedure for a setting that the extension needs and a server does not have: the setting exists only once the library is loaded, so this is
// the step after the Preload page and its restart.
const settingRemedy = "Set it for the cluster on the Configuration page (the cluster level), restart the servers that wait for it when the setting needs a restart (the restart of the Configuration page), then try again."

// libraryRemedy is the procedure when a library is not preloaded: the settings that the extension needs (if it names any) do not exist before the library is loaded,
// so they are set after the restart that loads it.
func libraryRemedy(e extregistry.Entry) string {
	r := "Add it on the Preload page and restart the servers."
	if len(e.Settings) > 0 {
		names := make([]string, 0, len(e.Settings))
		for _, s := range e.Settings {
			names = append(names, s.Name)
		}
		r += " The settings that the extension needs (" + strings.Join(names, ", ") + ") exist only after that restart: then set them for the cluster on the Configuration page, restart the servers that wait for them if a setting needs it, and switch the extension on."
	}
	return r
}

// installBlockers says why the database cannot take a cluster-wide install (every extension is switched on, updated and off through the sharding extension of the
// database, on every node): the same test that the install makes (pgClusterExt.Available), so that the plan and the request agree.
func installBlockers(f switchFacts) []api.SwitchBlocker {
	switch {
	case f.installErr != nil:
		return []api.SwitchBlocker{mkBlocker(blkNotChecked, "It could not be read whether this database has the sharding extension that installs extensions on every node.", "Bring the server back, then try again.", ke004, "servers")}
	case f.noInstall:
		return []api.SwitchBlocker{mkBlocker(blkUnsupported, "This database has no cluster-wide install of extensions: an extension is switched on, updated and off through the sharding extension of the database, on every node, and sharding is off in this database.",
			"Switch sharding on for the database (the sharding setting of the database), or use a database that has it on; then try again.", "", "servers")}
	}
	return nil
}

// installAvailable reads whether the database can take a cluster-wide install, into the facts of a switch.
func (o *Ops) installAvailable(ctx context.Context, db string, f *switchFacts) {
	f.db = db
	ok, err := o.clusterExt().Available(ctx, db)
	f.installErr, f.noInstall = err, err == nil && !ok
}

// restartPlanFor is the restart plan of a preload library the extension needs and no server loads; nil when the libraries are loaded everywhere.
func (o *Ops) restartPlanFor(ctx context.Context, e extregistry.Entry, g gathered) *api.PreloadRestartPlan {
	if !e.NeedsPreload {
		return nil
	}
	need := false
	for _, s := range g.reachable() {
		for _, l := range e.Preload {
			need = need || !hasLib(s.Preload, l)
		}
	}
	if !need {
		return nil
	}
	return o.restartPlan(ctx, extregistry.DirectionAdd)
}

// facts reads what the decision needs.
func (o *Ops) facts(ctx context.Context, db, name string, e extregistry.Entry, listed bool, wantOn bool, version string) (switchFacts, error) {
	f := switchFacts{version: version}
	o.installAvailable(ctx, db, &f)
	f.g = o.gather(ctx, db, e.FilePaths())
	f.major = majorOf(f.g.states)
	if fu, err := o.featureUseAll(ctx, db, f.g); err == nil {
		f.features, f.featuresKnow = fu, true
	} else {
		f.featuresErr = err
	}
	if !wantOn && installedAnywhere(f.g, name) {
		n, items, err := o.dependentsAll(ctx, db, name, f.g)
		f.dependentsErr = err
		f.dependents = n
		for _, d := range items {
			f.dependentObject = append(f.dependentObject, d.Name)
		}
	}
	return f, nil
}

// checkExtensionArgs holds the version and the schema of a request that names them (install, update, switch plan) to what the contract declares: a version of
// at most 64 characters and a schema that is a valid schema name (at most 63).
func checkExtensionArgs(version, schema string) error {
	if len(version) > 64 {
		return problem.Validation("The request is invalid.", field("/version", "must be at most 64 characters", "maxLength"))
	}
	if schema != "" && !dbNameRE.MatchString(schema) {
		return problem.Validation("The request is invalid.", field("/schema", "is not a valid schema name", "pattern"))
	}
	return nil
}

// PlanSwitch is planDatabaseExtensionSwitch.
func (o *Ops) PlanSwitch(ctx context.Context, db, name string, req api.ExtensionSwitchPlanRequest) (api.ExtensionSwitchPlan, error) {
	out := api.ExtensionSwitchPlan{ExtensionName: name, State: req.State, Checks: []api.PlanCheck{}, LocksApplied: []string{}, Blockers: []api.SwitchBlocker{}}
	if err := o.checkDatabase(ctx, db); err != nil {
		return out, err
	}
	if req.State != "on" && req.State != "off" {
		return out, problem.Validation("The request is invalid.", field("/state", "must be on or off", "enum"))
	}
	if !extNameRE.MatchString(name) {
		return out, problem.New(problem.NotFound, "No such extension name.")
	}
	if err := checkExtensionArgs(req.Version, req.Schema); err != nil {
		return out, err
	}
	e, listed := o.registry().Lookup(name)
	on := req.State == "on"
	f, err := o.facts(ctx, db, name, e, listed, on, req.Version)
	if err != nil {
		return out, err
	}
	f.schema = req.Schema
	if on {
		out.Blockers = o.onBlockers(name, e, listed, f)
		if listed && e.Installable() {
			if v, ok := e.VersionsFor(f.major); ok {
				out.Version = strp(v.Default)
				if req.Version != "" {
					out.Version = strp(req.Version)
				}
				if sp := spreadOf(f.g, name, e, listed); sp.partial() && sp.consistent() {
					out.Version = strp(sp.versions[0])
				}
			}
			out.LocksApplied = nzs(e.Locks)
			for _, b := range out.Blockers {
				if b.Code == blkLibrary { // the plan comes with the blocker that it answers
					out.RestartPlan = o.restartPlanFor(ctx, e, f.g)
				}
			}
		}
	} else {
		out.Blockers = o.offBlockers(name, f)
		if v := installedVersion(f.g, name); v != "" {
			out.Version = strp(v)
		}
	}
	out.Checks = planChecks(o, name, e, listed, on, f, out.Blockers)
	out.Allowed = len(out.Blockers) == 0
	return out, nil
}

func installedVersion(g gathered, name string) string {
	for _, s := range g.reachable() {
		if in, ok := s.Installed[name]; ok {
			return in.Version
		}
	}
	return ""
}

// planChecks turns the facts and the blockers into the checks of the plan: a check fails when a blocker of its group exists.
func planChecks(o *Ops, name string, e extregistry.Entry, listed, on bool, f switchFacts, blockers []api.SwitchBlocker) []api.PlanCheck {
	has := func(codes ...string) string {
		var msgs []string
		for _, b := range blockers {
			for _, c := range codes {
				if b.Code == c {
					msgs = append(msgs, b.Reason)
				}
			}
		}
		return strings.Join(msgs, " ")
	}
	chk := func(n string, groupFailed string, okText string) api.PlanCheck {
		if groupFailed != "" {
			return api.PlanCheck{Name: n, State: "failed", Detail: groupFailed}
		}
		return api.PlanCheck{Name: n, State: "ok", Detail: okText}
	}
	if !on {
		return []api.PlanCheck{chk("dependents", has(blkDependents, blkNotInstalled, blkUnreachable, blkRefused, blkNotChecked), "nothing depends on the extension"),
			chk("sharding", has(blkUnsupported), "the database takes a cluster-wide removal")}
	}
	reg := chk("registry", has(blkNotListed, blkRefused, blkNotBundled), "listed and bundled")
	if !listed && o.ExtAllowUnlisted && reg.State == "ok" {
		reg.Detail = "not listed: accepted as unsupported by the escape hatch of the configuration file"
	}
	checks := []api.PlanCheck{reg}
	if !listed || !e.Installable() {
		return checks
	}
	checks = append(checks,
		chk("packages", has(blkPackage, blkFilesMissing, blkFilesDiffer, blkUnreachable), "the bundled files match the registry on every server"),
		chk("version", has(blkVersionDiffer), "every server has one version"),
		chk("preload", has(blkLibrary), "the libraries are loaded"),
		chk("requirements", has(blkRequirement, blkInstalled), "the requirements are met"),
		chk("sharding", has(blkUnsupported), "the database takes a cluster-wide install"),
	)
	if f.featuresKnow {
		checks = append(checks, chk("features", has(blkFeatureInUse, blkFeatureLocked, blkNotChecked), "no feature the extension needs is in use or locked"))
	} else {
		checks = append(checks, api.PlanCheck{Name: "features", State: "notChecked", Detail: "the use of the features could not be read"})
	}
	return checks
}

// ---------------------------------------------------------------- the catalogue

// GetDatabaseExtensionCatalogue is getDatabaseExtensionCatalogue.
func (o *Ops) GetDatabaseExtensionCatalogue(ctx context.Context, db string) (api.DatabaseExtensionCatalogue, error) {
	r := o.registry()
	out := api.DatabaseExtensionCatalogue{DatabaseName: db, Revision: r.Revision(), Items: []api.DatabaseExtensionCatalogueEntry{}}
	if err := o.checkDatabase(ctx, db); err != nil {
		return out, err
	}
	g := o.gather(ctx, db, o.allPaths())
	out.Partial, out.MissingServers = len(g.missing) > 0, g.missing
	major := majorOf(g.states)
	features, featuresErr := o.featureUseAll(ctx, db, g)
	var install switchFacts
	o.installAvailable(ctx, db, &install)
	for _, e := range r.Entries() {
		item := api.DatabaseExtensionCatalogueEntry{
			Name: e.Name, Summary: e.Summary, Description: e.Description, ExtensionConflicts: otherConflicts(e), Status: apiStatus(e.Status), Bundled: e.Bundled, Servers: []api.ExtensionServerState{}, PreloadLibraries: nzs(e.Preload),
			Compatibility: compat(e), Scope: "database",
		}
		if e.Reason != "" {
			item.Reason = strp(e.Reason)
		}
		if e.SQLState != "" {
			item.SQLState = strp(e.SQLState)
		}
		if e.Overlaps != "" {
			item.Overlaps = strp(e.Overlaps)
		}
		if e.Installable() {
			if v, ok := e.VersionsFor(major); ok {
				item.TargetVersion = strp(v.Default)
			}
		}
		worst := "notApplicable"
		versions := map[string]bool{}
		for _, s := range g.states {
			ss := api.ExtensionServerState{ServerID: s.Server, DigestState: digestStateOf(e, s)}
			if s.Reachable {
				_, ss.Available = s.Available[e.Name]
				if in, ok := s.Installed[e.Name]; ok {
					ss.InstalledVersion = strp(in.Version)
					item.Installed = true
					versions[in.Version] = true
				}
				switch ss.DigestState {
				case "match":
					m := true
					ss.PackageMatches = &m
				case "mismatch", "missing":
					m := false
					ss.PackageMatches = &m
				}
			}
			worst = worseDigest(worst, ss.DigestState)
			item.Servers = append(item.Servers, ss)
		}
		item.DigestState = worst
		if len(versions) == 1 {
			for v := range versions {
				item.Version = strp(v)
			}
		}
		f := switchFacts{g: g, major: major, features: features, featuresKnow: featuresErr == nil, featuresErr: featuresErr, db: install.db, noInstall: install.noInstall, installErr: install.installErr}
		if item.Installed {
			if e.Installable() {
				n, items, err := o.dependentsAll(ctx, db, e.Name, g)
				f.dependentsErr, f.dependents = err, n
				for _, d := range items {
					f.dependentObject = append(f.dependentObject, d.Name)
				}
			}
			bl := o.offBlockers(e.Name, f)
			item.Switch = api.ExtensionSwitch{CanTurnOff: len(bl) == 0, Blockers: bl}
			// An extension that is on some servers only (made with SQL, for example by pg_restore) can also be switched on: the install completes it.
			if sp := spreadOf(g, e.Name, e, true); e.Installable() && sp.partial() {
				f.version, f.schema = "", ""
				item.Switch.CanTurnOn = len(o.onBlockers(e.Name, e, true, f)) == 0
			}
		} else {
			bl := o.onBlockers(e.Name, e, true, f)
			item.Switch = api.ExtensionSwitch{CanTurnOn: len(bl) == 0, Blockers: bl}
		}
		if item.Switch.Blockers == nil {
			item.Switch.Blockers = []api.SwitchBlocker{}
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

// worseDigest keeps the worst of two digest states: missing, then mismatch, then unknown, then match, then notApplicable.
func worseDigest(a, b string) string {
	rank := map[string]int{"missing": 5, "mismatch": 4, "unknown": 3, "match": 2, "notApplicable": 1}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// servers lists the servers of a gathered state.
func servers(g gathered) []string {
	out := make([]string, 0, len(g.states))
	for _, s := range g.states {
		out = append(out, s.Server)
	}
	return out
}

// mapGroupServer is the server that holds the primary of the map group (group 0), read from the catalog of the instances. It FAILS CLOSED: when the catalog cannot be
// read, or names no primary of group 0 among the given servers, the answer is an error and never this server, because a read-back or a list that guessed would say
// "installed" about a node that is not the one that must have the extension.
func (o *Ops) mapGroupServer(ctx context.Context, among []string) (string, error) {
	ins, err := o.topology().Instances(ctx)
	if err != nil {
		return "", fmt.Errorf("the primary of the map group cannot be determined: %w", err)
	}
	for _, in := range ins {
		if in.Group == 0 && in.Role == "primary" {
			for _, s := range among {
				if s == in.Server {
					return in.Server, nil
				}
			}
		}
	}
	return "", errors.New("the primary of the map group cannot be determined: the catalog names none among the servers of the task")
}
