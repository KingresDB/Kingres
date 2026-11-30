// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Bundled extensions: only tested versions ship inside the KingresDB packages (the deb and the image), in one folder for extensions, and kingresd checks the
// files against the digests of the registry before an extension is switched on. Nothing is downloaded.

// States of the digest check of an entry on one server.
const (
	// DigestMatch: every file of the entry is there and has the digest of the registry.
	DigestMatch = "match"
	// DigestMismatch: a file has another digest than the registry's.
	DigestMismatch = "mismatch"
	// DigestMissing: a file of the entry is not on the server.
	DigestMissing = "missing"
	// DigestNotApplicable: the entry has no list of files (a contrib extension, or one that is not bundled).
	DigestNotApplicable = "notApplicable"
)

// ExtdirPrefix starts the path of a bundled file: the extensions directory of the installed layout.
const (
	ExtdirPrefix = "$extdir/"
)

func validBundle(e Entry, w string, add func(string, ...any)) {
	if e.Bundled && e.Status == StatusRefused {
		add("%s: a refused entry cannot be bundled", w)
	}
	if e.Bundled && e.TestedVersion == "" {
		add("%s: a bundled entry needs its testedVersion", w)
	}
	if e.TestedVersion != "" && e.Status != StatusRefused {
		found := false
		for _, v := range e.Versions {
			for _, x := range v.Versions {
				found = found || x == e.TestedVersion
			}
		}
		if !found {
			add("%s: testedVersion %q is not one of its versions", w, e.TestedVersion)
		}
	}
	if e.Contrib && !e.Bundled {
		add("%s: contrib marks a bundled entry", w)
	}
	if e.Contrib && len(e.Files) > 0 {
		add("%s: a contrib entry lists no files", w)
	}
	if !e.Bundled && len(e.Files) > 0 {
		add("%s: only a bundled entry lists files", w)
	}
	byMajor := map[int]bool{}
	for _, f := range e.Files {
		if strings.Contains(f.Path, "://") || !strings.HasPrefix(f.Path, ExtdirPrefix) ||
			strings.Contains(f.Path, "..") || len(f.Path) <= len(ExtdirPrefix) {
			add("%s: file path %q must start with $extdir/ and name a file below it", w, f.Path)
		}
		if f.Platform != "" && !platformRE.MatchString(f.Platform) {
			add("%s: the platform %q of %q is not a platform key (ubuntu2404-amd64, el9, fc44)", w, f.Platform, f.Path)
		}
		if !hex64(f.SHA256) {
			add("%s: the sha256 of %q must be 64 lower-case hexadecimal characters", w, f.Path)
		}
		if _, ok := e.VersionsFor(f.Major); !ok {
			add("%s: file %q is for major %d, which the entry does not list", w, f.Path, f.Major)
		}
		if f.PlatformOf() == DefaultPlatform {
			byMajor[f.Major] = true
		}
	}
	if e.Bundled && !e.Contrib {
		for _, v := range e.Versions {
			if !byMajor[v.Major] {
				add("%s: a bundled entry that is not contrib needs files for major %d", w, v.Major)
			}
		}
	}
}

func hex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// FilePaths returns the paths of the files that the entry lists, for every major, without duplicates.
func (e Entry) FilePaths() []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range e.Files {
		if !seen[f.Path] {
			seen[f.Path] = true
			out = append(out, f.Path)
		}
	}
	return out
}

// DefaultPlatform is the platform of the files that name none: the Debian package and the image, built on Ubuntu 24.04 for amd64.
const DefaultPlatform = "ubuntu2404-amd64"

var platformRE = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9_]+)*$`)

// PlatformOf is the platform of a file.
func (f BundledFile) PlatformOf() string {
	if f.Platform == "" {
		return DefaultPlatform
	}
	return f.Platform
}

// FilesFor returns the files the entry lists for a PostgreSQL major on the default platform (the one of the Debian package and the image).
func (e Entry) FilesFor(major int) []BundledFile { return e.FilesForPlatform(major, DefaultPlatform) }

// FilesForPlatform returns the files the entry lists for a major on a platform.
func (e Entry) FilesForPlatform(major int, platform string) []BundledFile {
	var out []BundledFile
	for _, f := range e.Files {
		if f.Major == major && f.PlatformOf() == platform {
			out = append(out, f)
		}
	}
	return out
}

// CheckFiles is CheckFilesPlatform for the default platform.
func (e Entry) CheckFiles(major int, found map[string]string) (state, detail string) {
	return e.CheckFilesPlatform(major, DefaultPlatform, found)
}

// CheckFilesPlatform compares the SHA-256 digests found on one server with the registry's set for the platform that the server runs (the platform line of its BUILD-INFO).
// An entry that ships files and has no set for that platform (the RPM build has not added its set yet) is DigestMissing: it fails closed and never passes.
func (e Entry) CheckFilesPlatform(major int, platform string, found map[string]string) (state, detail string) {
	files := e.FilesForPlatform(major, platform)
	if len(files) == 0 {
		if e.Bundled && !e.Contrib {
			return DigestMissing, "the registry has no digests of this entry for the platform " + platform
		}
		return DigestNotApplicable, ""
	}
	var missing, differ []string
	for _, f := range files {
		switch have := found[f.Path]; {
		case have == "":
			missing = append(missing, f.Path)
		case have != f.SHA256:
			differ = append(differ, f.Path+" (found "+have+")")
		}
	}
	switch {
	case len(missing) > 0:
		return DigestMissing, fmt.Sprintf("%s is not on this server", strings.Join(missing, ", "))
	case len(differ) > 0:
		return DigestMismatch, fmt.Sprintf("%s does not have the digest of the registry", strings.Join(differ, ", "))
	}
	return DigestMatch, ""
}

// The components of KingresDB that an extension can duplicate, with the words a reason uses for each. An extension that duplicates one is never added to the
// registry as supported: it is a refused entry of the class refused.
var components = map[string]string{
	"sharding": "sharding", "timePartitioning": "time partitioning", "ledger": "ledger", "columnar": "columnar", "sketches": "sketch", "failover": "failover",
}

// Components lists the component names in their fixed order.
var Components = []string{"sharding", "timePartitioning", "ledger", "columnar", "sketches", "failover"}

// validRefusedClass: the class refused and the status refused go together; a refused entry says which component it overlaps and its reason names it.
func validRefusedClass(e Entry, w string, add func(string, ...any)) {
	isClass := false
	for _, c := range e.Classes {
		isClass = isClass || c == "refused"
	}
	switch {
	case isClass != (e.Status == StatusRefused):
		add("%s: the class refused and the status refused go together", w)
	case isClass && len(e.Classes) != 1:
		add("%s: a refused entry has the class refused and no other", w)
	}
	if e.Withheld {
		switch {
		case e.Status != StatusRefused:
			add("%s: only a refused entry can be withheld", w)
		case e.Overlaps != "":
			add("%s: a withheld entry names no overlap (it is not refused for duplicating a component)", w)
		case e.Reason == "":
			add("%s: a withheld entry needs a reason", w)
		}
		// A withheld entry ships and configures nothing: whatever it would need to be installed or switched on is refused, each on its own so that every problem is listed.
		for _, p := range []struct {
			set  bool
			what string
		}{
			{len(e.Settings) > 0, "required settings"},
			{e.WorkerSlots != 0, "workerSlots"},
			{len(e.Preload) > 0, "preload library"},
			{e.NeedsPreload, "needsPreload"},
			{len(e.Versions) > 0, "versions"},
			{len(e.Files) > 0, "files"},
		} {
			if p.set {
				add("%s: a withheld entry has no %s (it ships and configures nothing)", w, p.what)
			}
		}
		return
	}
	if e.Status != StatusRefused {
		if e.Overlaps != "" {
			add("%s: only a refused entry names an overlap", w)
		}
		return
	}
	label, ok := components[e.Overlaps]
	switch {
	case !ok:
		add("%s: a refused entry names the component it overlaps (one of %s)", w, strings.Join(Components, ", "))
	case !strings.Contains(strings.ToLower(e.Reason), label):
		add("%s: the reason must name the component %q", w, label)
	}
}

// printable says that every character of s is a printable ASCII character (space to tilde): the texts of the registry are shown in a console and written
// into the header for C, and nothing else belongs there.
func printable(s string) bool {
	for _, c := range s {
		if c < 0x20 || c > 0x7e {
			return false
		}
	}
	return true
}

// validText: the text fields of an entry are printable ASCII.
func validText(e Entry, w string, add func(string, ...any)) {
	texts := map[string]string{"summary": e.Summary, "reason": e.Reason, "schema": e.Schema, "needsWalLevel": e.NeedsWalLevel, "testedVersion": e.TestedVersion, "sqlState": e.SQLState}
	for i, l := range e.Limits {
		texts[fmt.Sprintf("limits[%d]", i)] = l
	}
	for i, c := range e.Conflicts {
		texts[fmt.Sprintf("conflicts[%d].text", i)] = c.Text
	}
	for _, v := range e.Versions {
		for _, x := range v.Versions {
			texts["a version"] = x
		}
	}
	names := make([]string, 0, len(texts))
	for k := range texts {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !printable(texts[k]) {
			add("%s: %s has a character that is not printable ASCII", w, k)
		}
	}
}

// validAlsoRefuses: only a refused entry lists further refused names, each an exact name or a prefix with a trailing *, and none of them may be the name (or the
// start of the name) of an entry that is not refused.
func validAlsoRefuses(e Entry, all []Entry, w string, add func(string, ...any)) {
	if len(e.AlsoRefuses) > 0 && e.Status != StatusRefused {
		add("%s: only a refused entry has alsoRefuses", w)
	}
	for _, p := range e.AlsoRefuses {
		base := strings.TrimSuffix(p, "*")
		if base == "" || !nameRE(base) || strings.Count(p, "*") > 1 {
			add("%s: alsoRefuses %q is not a name or a prefix with a trailing *", w, p)
			continue
		}
		for _, o := range all {
			if o.Status != StatusRefused && matchesAny([]string{p}, o.Name) {
				add("%s: alsoRefuses %q would refuse the supported entry %s", w, p, o.Name)
			}
		}
	}
}
