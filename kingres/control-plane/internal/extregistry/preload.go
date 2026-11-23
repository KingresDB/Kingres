// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"fmt"
	"sort"
	"strings"
)

// The rules of the cluster-wide preload list (design, "Preload allowlist"). The effective list is the fixed head, which an operator never changes and which
// always comes first in its own order, followed by the extra libraries in the order of the registry's preloadRank, so that the order does not depend on the
// order in which an operator added them.

// PreloadProblem is one reason a list of extra libraries is refused.
type PreloadProblem struct {
	Library string
	Message string
}

// ValidatePreload checks a list of extra libraries against the registry: every one is a library of an entry that kingresd may install, none is
// listed twice, and none is in the fixed head. It returns every problem, sorted by library.
func (r *Registry) ValidatePreload(fixed, extra []string) []PreloadProblem {
	var out []PreloadProblem
	isFixed := map[string]bool{}
	for _, f := range fixed {
		isFixed[f] = true
	}
	seen := map[string]bool{}
	for _, l := range extra {
		switch _, ok := r.PreloadEntry(l); {
		case isFixed[l]:
			out = append(out, PreloadProblem{l, "is one of the fixed libraries, which are always loaded first"})
		case seen[l]:
			out = append(out, PreloadProblem{l, "is listed twice"})
		case !ok:
			out = append(out, PreloadProblem{l, "is not a preload library of the extension registry"})
		}
		seen[l] = true
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Library < out[j].Library })
	return out
}

// SortedExtra returns the libraries in the order of the registry's rank.
func (r *Registry) SortedExtra(libs []string) []string { return r.sortByRank(libs) }

// Effective returns the value of shared_preload_libraries: the fixed head, then the extra libraries by rank. It refuses a list that ValidatePreload refuses.
func (r *Registry) Effective(fixed, extra []string) ([]string, error) {
	if p := r.ValidatePreload(fixed, extra); len(p) > 0 {
		msgs := make([]string, len(p))
		for i, x := range p {
			msgs[i] = x.Library + " " + x.Message
		}
		return nil, fmt.Errorf("extregistry: %s", strings.Join(msgs, "; "))
	}
	return append(append([]string(nil), fixed...), r.sortByRank(extra)...), nil
}

// Direction of a change of the preload list.
const (
	DirectionNone   = "none"
	DirectionAdd    = "add"
	DirectionRemove = "remove"
)

// PreloadDirection says how the list changes: add when a library is added and none removed, remove when one is removed and none added. A change that does both
// is "add" followed by "remove" in two steps and is refused by the caller (the order that is safe for one is unsafe for the other).
func PreloadDirection(oldExtra, newExtra []string) (direction string, added, removed []string, err error) {
	o, n := map[string]bool{}, map[string]bool{}
	for _, l := range oldExtra {
		o[l] = true
	}
	for _, l := range newExtra {
		n[l] = true
	}
	for _, l := range newExtra {
		if !o[l] {
			added = append(added, l)
		}
	}
	for _, l := range oldExtra {
		if !n[l] {
			removed = append(removed, l)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	switch {
	case len(added) > 0 && len(removed) > 0:
		return DirectionNone, added, removed, fmt.Errorf("a change cannot add %s and remove %s at once: the restart order that is safe for adding is not safe for removing", strings.Join(added, ", "), strings.Join(removed, ", "))
	case len(added) > 0:
		return DirectionAdd, added, nil, nil
	case len(removed) > 0:
		return DirectionRemove, nil, removed, nil
	}
	return DirectionNone, nil, nil, nil
}

// Instance is one PostgreSQL instance of the cluster, as the restart order needs it.
type Instance struct {
	Server string
	ID     int
	// Port is the port of the instance; the server that restarts it finds its own directory of the instance by it (the id of the catalog is not the
	// name of the directory of a standby).
	Port int
	// Role is "primary" or "standby".
	Role string
	// Group is the shard group; 0 is the map group.
	Group int
	// HasStandby is true for a primary whose group has a standby (its restart is then not an outage).
	HasStandby bool
}

// Outage says whether the restart of the instance is an outage of its group: a primary that has no standby.
func (i Instance) Outage() bool { return i.Role == "primary" && !i.HasStandby }

// RestartOrder returns the order in which the instances restart for a change of the preload list.
//
// Adding a library: every standby first, then every primary, and in each of the two phases the map group last. A standby that loads a library before its
// primary is harmless; a primary that loads it first could write WAL that a standby cannot replay.
// Removing a library: every primary first, then every standby (no node keeps writing records that the others no longer understand), the map group last
// within a phase. The remaining order is by group, server and instance id, so that it is the same on every call. The list is empty for DirectionNone.
func RestartOrder(direction string, instances []Instance) []Instance {
	if direction != DirectionAdd && direction != DirectionRemove {
		return nil
	}
	first, second := "standby", "primary"
	if direction == DirectionRemove {
		first, second = "primary", "standby"
	}
	phase := func(role string) []Instance {
		var p []Instance
		for _, in := range instances {
			if in.Role == role {
				p = append(p, in)
			}
		}
		sort.SliceStable(p, func(a, b int) bool {
			ma, mb := p[a].Group == 0, p[b].Group == 0
			if ma != mb {
				return mb // the map group goes last
			}
			if p[a].Group != p[b].Group {
				return p[a].Group < p[b].Group
			}
			if p[a].Server != p[b].Server {
				return p[a].Server < p[b].Server
			}
			return p[a].ID < p[b].ID
		})
		return p
	}
	return append(phase(first), phase(second)...)
}

// RemovalBlockers returns the extensions that need a library the new list drops, among the installed extension names given: a library cannot be removed while
// an extension that needs it is installed in any database.
func (r *Registry) RemovalBlockers(removed []string, installed map[string][]string) map[string][]string {
	out := map[string][]string{}
	for _, lib := range removed {
		for _, e := range r.NeedingLibrary(lib) {
			if dbs := installed[e.Name]; len(dbs) > 0 {
				out[lib] = append(out[lib], e.Name+" ("+strings.Join(dbs, ", ")+")")
			}
		}
	}
	return out
}
