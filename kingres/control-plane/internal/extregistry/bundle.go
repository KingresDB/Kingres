// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"fmt"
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
		if !hex64(f.SHA256) {
			add("%s: the sha256 of %q must be 64 lower-case hexadecimal characters", w, f.Path)
		}
		if _, ok := e.VersionsFor(f.Major); !ok {
			add("%s: file %q is for major %d, which the entry does not list", w, f.Path, f.Major)
		}
		byMajor[f.Major] = true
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

// FilesFor returns the files the entry lists for a PostgreSQL major.
func (e Entry) FilesFor(major int) []BundledFile {
	var out []BundledFile
	for _, f := range e.Files {
		if f.Major == major {
			out = append(out, f)
		}
	}
	return out
}

// CheckFiles compares the SHA-256 digests found on one server with the registry. found maps a path of the entry to the digest of the file on the server,
// and has "" (or no key) for a file that is not there. The state is DigestMissing before DigestMismatch when both occur; the detail names the files.
func (e Entry) CheckFiles(major int, found map[string]string) (state, detail string) {
	files := e.FilesFor(major)
	if len(files) == 0 {
		return DigestNotApplicable, ""
	}
	var missing, differ []string
	for _, f := range files {
		switch have := found[f.Path]; {
		case have == "":
			missing = append(missing, f.Path)
		case have != f.SHA256:
			differ = append(differ, f.Path)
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
