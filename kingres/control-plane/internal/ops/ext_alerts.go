// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/partsched"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sysdb"
)

// The alerts of extension management (contract 0.35.0): extensionDiffers, extensionUnmanaged and preloadDiffers. The manager leader reads every server with the
// same reader as the catalogue and raises or clears them; the check of the sharding extension (check_cluster) is not needed for them, so they are raised in
// this phase.
const (
	AlertExtensionDiffers   = "extensionDiffers"
	AlertExtensionUnmanaged = "extensionUnmanaged"
	AlertPreloadDiffers     = "preloadDiffers"
)

// ExtAlertKinds are the kinds this check owns.
var ExtAlertKinds = []string{AlertExtensionDiffers, AlertExtensionUnmanaged, AlertPreloadDiffers}

// extFinding is one alert that the servers justify.
type extFinding struct{ kind, subject, message string }

func extSubject(db, ext string) string {
	return "database:" + api.SubjectEscape(db) + "|aspect:" + api.SubjectEscape(ext)
}

// extFindings reads every database and the preload list of every server. unreadDB are the databases for which a server could not be read (their alerts are
// neither raised away nor cleared on that evidence), and preloadUnread says the same for the preload lists.
func (o *Ops) extFindings(ctx context.Context) (out []extFinding, unreadDB map[string]bool, preloadUnread bool, err error) {
	unreadDB = map[string]bool{}
	dbs, err := o.databaseNames(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	reg := o.registry()
	for _, db := range dbs {
		g := o.gather(ctx, db, o.allPaths())
		if len(g.reachable()) == 0 || len(g.missing) > 0 {
			unreadDB[db] = true
		}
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
		for _, n := range sorted {
			e, listed := reg.Lookup(n)
			if !listed && !ownExtensions[n] {
				out = append(out, extFinding{AlertExtensionUnmanaged, extSubject(db, n), fmt.Sprintf("The extension %s is installed in database %s and is not in the registry of supported extensions: it is not supported, not copied to a new server and not updated by the cluster.", n, db)})
				continue
			}
			if why := extDiffers(e, listed, n, g); why != "" {
				out = append(out, extFinding{AlertExtensionDiffers, extSubject(db, n), fmt.Sprintf("The extension %s in database %s is not the same on every server: %s", n, db, why+extHint(n, listed, g))})
			}
		}
	}
	// The system database is not one of those: its copy on the primary of every shard group is read from the catalog, and reported when it is behind its package.
	behind, unreadSys, berr := o.SystemExtensionsBehind(ctx)
	if berr != nil {
		o.Log.Debug("the system database of a primary could not be read", "error", berr)
	}
	if unreadSys {
		unreadDB[sysdb.Database] = true
	}
	out = append(out, systemBehindFindings(behind)...)
	g := o.gather(ctx, "postgres", nil)
	preloadUnread = len(g.missing) > 0 || len(g.reachable()) == 0
	out = append(out, o.preloadFindings(ctx, g)...)
	return out, unreadDB, preloadUnread, nil
}

// extDiffers says why an installed extension differs between the reachable servers: another version or schema, a server that lacks it, or (for a bundled
// entry with files) a file that is missing or has another digest where it is installed.
func extDiffers(e extregistry.Entry, listed bool, name string, g gathered) string {
	versions, schemas := map[string]bool{}, map[string]bool{}
	var lacking, badFiles []string
	for _, s := range g.reachable() {
		in, ok := s.Installed[name]
		if !ok {
			if !(listed && e.Placement == extregistry.PlacementMapGroup) { // an extension of the map group lives on its primary only
				lacking = append(lacking, s.Server)
			}
			continue
		}
		versions[in.Version], schemas[in.Schema] = true, true
		if listed {
			if st := digestStateOf(e, s); st == "mismatch" || st == "missing" {
				badFiles = append(badFiles, s.Server)
			}
		}
	}
	var why []string
	if len(versions) > 1 {
		why = append(why, "the versions differ")
	}
	if len(schemas) > 1 {
		why = append(why, "the schemas differ")
	}
	if len(lacking) > 0 {
		why = append(why, "servers without it: "+strings.Join(lacking, ", "))
	}
	if len(badFiles) > 0 {
		why = append(why, "files that do not match the registry on: "+strings.Join(badFiles, ", "))
	}
	return strings.Join(why, "; ")
}

// CheckExtensionAlerts raises the alerts that the servers justify and clears the open ones that they no longer justify, except where a server could not be
// read (an alert of such a database, or the preload alerts, stays as it is).
func (o *Ops) CheckExtensionAlerts(ctx context.Context, sink partsched.Alerts) error {
	findings, unreadDB, preloadUnread, err := o.extFindings(ctx)
	if err != nil {
		return fmt.Errorf("reading the extensions of the servers: %w", err)
	}
	want := map[partsched.OpenAlert]string{}
	for _, f := range findings {
		want[partsched.OpenAlert{Kind: f.kind, Subject: f.subject}] = f.message
	}
	open, err := sink.Open(ctx, ExtAlertKinds)
	if err != nil {
		return fmt.Errorf("reading the open alerts: %w", err)
	}
	keys := make([]partsched.OpenAlert, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Kind+keys[i].Subject < keys[j].Kind+keys[j].Subject })
	var first error
	for _, k := range keys {
		if err := sink.Raise(ctx, k.Kind, "warning", k.Subject, want[k]); err != nil && first == nil {
			first = err
		}
	}
	for _, a := range open {
		if _, ok := want[a]; ok {
			continue
		}
		if a.Kind == AlertPreloadDiffers && preloadUnread {
			continue
		}
		if a.Kind != AlertPreloadDiffers {
			head, _, _ := strings.Cut(a.Subject, "|")
			if unreadDB[api.SubjectUnescape(strings.TrimPrefix(head, "database:"))] {
				continue
			}
		}
		if err := sink.Clear(ctx, a.Kind, a.Subject); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// preloadFindings compares the configured preload list of every reachable server with the cluster's record (the extra libraries in the order of the registry's
// rank): a server whose list has no libraries at all, or whose extras are not the record's, is reported, also when every server has the same list. A record
// that cannot be read falls back to the first server with a list. A preload-extra file of this server that is not valid is reported too.
func (o *Ops) preloadFindings(ctx context.Context, g gathered) []extFinding {
	var out []extFinding
	fixed := map[string]bool{}
	for _, f := range o.fixedPreload() {
		fixed[f] = true
	}
	extrasOf := func(list []string) []string {
		var x []string
		for _, l := range list {
			if !fixed[l] {
				x = append(x, l)
			}
		}
		return x
	}
	record, rerr := o.preloadStore().Get(ctx)
	want := o.registry().SortedExtra(record)
	var ref *extServerState
	flagged := map[string]bool{}
	for _, st := range g.reachable() {
		st := st
		subject := "server:" + api.SubjectEscape(st.Server)
		if len(st.PreloadConfigured) == 0 {
			flagged[st.Server] = true
			out = append(out, extFinding{AlertPreloadDiffers, subject, fmt.Sprintf("Server %s has no configured preload list: its files could not be read or hold none.", st.Server)})
			continue
		}
		if rerr == nil {
			if got := extrasOf(st.PreloadConfigured); !equalLists(got, want) {
				flagged[st.Server] = true
				out = append(out, extFinding{AlertPreloadDiffers, subject, fmt.Sprintf("The preload list of server %s has the extra libraries [%s], the cluster's record has [%s].", st.Server, strings.Join(got, ","), strings.Join(want, ","))})
			}
			continue
		}
		if ref == nil {
			ref = &st
		} else if !equalLists(st.PreloadConfigured, ref.PreloadConfigured) {
			out = append(out, extFinding{AlertPreloadDiffers, subject, fmt.Sprintf("The preload list of server %s (%s) differs from that of server %s (%s).", st.Server, strings.Join(st.PreloadConfigured, ","), ref.Server, strings.Join(ref.PreloadConfigured, ","))})
		}
	}
	if rerr == nil {
		out = append(out, o.preloadInstanceFindings(ctx, g, want, extrasOf, flagged)...)
	}
	if b, err := o.preloadLocal(); err == nil {
		if _, err := b.ExtraPreload(); err != nil {
			out = append(out, extFinding{AlertPreloadDiffers, "server:" + api.SubjectEscape(o.ServerHost), fmt.Sprintf("The file of the extra preload libraries of server %s is not valid (%s): its instances start with the fixed libraries only.", o.ServerHost, clipText(err.Error()))})
		}
	}
	return out
}

// preloadInstanceFindings compares every INSTANCE of every reachable server (standbys and the instances of the other groups included) with the cluster's record: an
// instance whose managed file has other extra libraries is reported at once, one that runs other extra libraries after two evaluations in a row (a restart that
// is going on, or the minutes between a write and a restart, must not raise it). The subject is server:<id>|aspect:instance:<n>. It also stands while a preload task waits or is paused (the alert is how the operator sees it).
// A standby that is being copied has no list to compare and is left out; the state page shows it.
func (o *Ops) preloadInstanceFindings(ctx context.Context, g gathered, want []string, extrasOf func([]string) []string, flagged map[string]bool) []extFinding {
	var names []string
	states := map[string]extServerState{}
	for _, s := range g.reachable() {
		names = append(names, s.Server)
		states[s.Server] = s
	}
	view := o.preloadCluster(ctx, names, states)
	var out []extFinding
	var running []string
	messages := map[string]string{}
	for _, in := range view.Instances {
		if in.State == instCopying || in.State == instUnknown {
			continue
		}
		subject := "server:" + api.SubjectEscape(in.Server) + "|aspect:instance:" + fmt.Sprint(in.ID)
		if in.HasConfig && !flagged[in.Server] {
			if got := extrasOf(in.Configured); !equalLists(got, want) {
				out = append(out, extFinding{AlertPreloadDiffers, subject, fmt.Sprintf("The preload list in the file of instance %d (%s of group %d) on server %s has the extra libraries [%s], the cluster's record has [%s].", in.ID, in.Role, in.Group, in.Server, strings.Join(got, ","), strings.Join(want, ","))})
				continue
			}
		}
		if in.State == instRunning && in.LoadedKnown {
			if got := extrasOf(in.Loaded); !equalLists(got, want) {
				running = append(running, subject)
				messages[subject] = fmt.Sprintf("Instance %d (%s of group %d) on server %s runs the extra libraries [%s], the cluster's record has [%s]: it was started before the list changed or was copied while it changed. Restart it.", in.ID, in.Role, in.Group, in.Server, strings.Join(got, ","), strings.Join(want, ","))
			}
		}
	}
	for s := range o.preloadGrace.observe(running) {
		out = append(out, extFinding{AlertPreloadDiffers, s, messages[s]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].subject < out[j].subject })
	return out
}

// extHint says what the operator does about an extension that a server lacks: the install completes a listed extension (it keeps the one that exists), and the
// sharding setting of the database makes kingres_shard on every server. Nothing is said when no server lacks it (the difference is a version or a file).
func extHint(name string, listed bool, g gathered) string {
	var e extregistry.Entry
	sp := spreadOf(g, name, e, false)
	if !sp.partial() {
		return ""
	}
	switch {
	case name == "kingres_shard":
		return ". Repeat the sharding setting of the database (sharding enabled) to make it on the servers that lack it."
	case listed:
		return ". Install it again: that makes it on the servers that lack it and keeps the one that exists."
	}
	return ""
}
