// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

// Package extregistry is the reviewed registry of third-party PostgreSQL extensions (phase 15, docs/design/extension-management-phase15.md, ADR 0029).
//
// The source is kingres/extensions/extensions.yaml. "go generate ./internal/extregistry" turns it into registry_gen.go (embedded in kingresd) and into
// the C header contrib/kingres_shard/src/ext_registry.h (compiled into the sharding extension). The package holds the types, the validation that the generator and the
// tests apply to the file, the lookups, the colour of an entry, and the rules of the preload list.
package extregistry

//go:generate go run ./gen -in ../../../extensions/extensions.yaml -go registry_gen.go -c ../../../../contrib/kingres_shard/src/ext_registry.h

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Status of an entry.
const (
	StatusSupported = "supported"
	StatusLocalOnly = "local-only"
	StatusRefused   = "refused"
)

// Placement of an entry.
const (
	PlacementEverywhere = "everywhere"
	PlacementMapGroup   = "mapGroup"
	PlacementPerNode    = "perNode"
)

// Colours of the compatibility of an entry.
const (
	ColourGreen = "green"
	ColourAmber = "amber"
	ColourRed   = "red"
)

// The features of KingresDB that an extension can lock (design, "Feature sets and mutual locks").
const (
	FeatureSharding = "sharding"
	FeatureMoves    = "moves"
	FeatureTimepart = "timepart"
	FeatureColumnar = "columnar"
	FeatureLedger   = "ledger"
	FeatureSketch   = "sketch"
	FeaturePushdown = "pushdown"
)

// Features lists the features in their fixed order.
var Features = []string{FeatureSharding, FeatureMoves, FeatureTimepart, FeatureColumnar, FeatureLedger, FeatureSketch, FeaturePushdown}

var (
	statuses   = map[string]bool{StatusSupported: true, StatusLocalOnly: true, StatusRefused: true}
	placements = map[string]bool{PlacementEverywhere: true, PlacementMapGroup: true, PlacementPerNode: true}
	classes    = map[string]bool{"pureTypes": true, "indexMethods": true, "preload": true, "hooks": true, "logicalDecoding": true, "conflicting": true, "workers": true, "refused": true}
)

// Classes lists the classes of the registry in the order of the design (A to G).
var Classes = []string{"pureTypes", "indexMethods", "preload", "hooks", "logicalDecoding", "conflicting", "workers", "refused"}

// MajorVersions are the versions an entry lists for one PostgreSQL major.
type MajorVersions struct {
	Major    int      `yaml:"major" json:"major"`
	Versions []string `yaml:"versions" json:"versions"`
	Default  string   `yaml:"default" json:"default"`
}

// Conflict is a line of the conflict matrix.
type Conflict struct {
	Feature string `yaml:"feature" json:"feature"`
	Text    string `yaml:"text" json:"text"`
}

// BundledFile is a file of a bundled extension and the SHA-256 it must have in the KingresDB package. Path starts with $libdir/ (the package library
// directory of pg_config) or $sharedir/ (the share directory); there is no URL: nothing is downloaded.
type BundledFile struct {
	Major  int    `yaml:"major" json:"major"`
	Path   string `yaml:"path" json:"path"`
	SHA256 string `yaml:"sha256" json:"sha256"`
	// Platform names the build that the digest is of: the files of a build of one operating system release and architecture are other bytes than those of another
	// (another compiler and libc). Empty means DefaultPlatform. A package of another platform (an RPM) adds its own set of digests, never "any of several" for one platform.
	Platform string `yaml:"platform" json:"platform,omitempty"`
}

// RequiredSetting is a setting of the server that the extension needs to do its job, checked on every server before the extension is switched on (a blocker, the
// code requirementMissing). Exactly one of Value (the setting must equal it), NotValue (it must not equal it) and AtMost (a whole number it must not exceed) is given.
// The setting exists only when the library of the extension is loaded, so the check is made after the preload.
type RequiredSetting struct {
	Name     string `yaml:"name" json:"name"`
	Value    string `yaml:"value" json:"value"`
	NotValue string `yaml:"notValue" json:"notValue"`
	AtMost   *int   `yaml:"atMost" json:"atMost"`
	// AuditList: the setting is a list of audit classes (pgaudit.log): it holds when the list, read as pgaudit reads it, names at least one class.
	AuditList bool `yaml:"auditList" json:"auditList,omitempty"`
	// DatabaseName: the setting names a user database (cron.database_name): a plain lower-case name that is not one of the databases of the system. That the database
	// exists, and has sharding on, is checked where the database list is known (the configuration policy and the switch plan), not here.
	DatabaseName bool `yaml:"databaseName" json:"databaseName,omitempty"`
	// Why is the sentence that the console shows with the blocker.
	Why string `yaml:"why" json:"why"`
}

// dbNameRE is the shape of a database name that kingresd makes (the same as the database operations accept).
var dbNameRE = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// systemDatabases are the databases that no extension is switched on in: PostgreSQL's own and the system database of kingresd.
var systemDatabases = map[string]bool{"postgres": true, "template0": true, "template1": true, "kingres_system": true}

// UserDatabaseName says whether a value has the shape of the name of a user database: not empty, not a database of the system.
func UserDatabaseName(v string) bool { return dbNameRE.MatchString(v) && !systemDatabases[v] }

// Holds says whether the value of the setting on a server is one that the extension can work with.
func (s RequiredSetting) Holds(have string) bool {
	switch {
	case s.DatabaseName:
		return UserDatabaseName(have)
	case s.AuditList:
		return len(AuditClasses(have)) > 0
	case s.AtMost != nil:
		n, err := strconv.Atoi(strings.TrimSpace(have))
		return err == nil && n <= *s.AtMost
	case s.NotValue != "":
		return have != s.NotValue
	}
	return have == s.Value
}

// auditClassNames are the classes that pgaudit.log can name; "all" is every one of them.
var auditClassNames = []string{"read", "write", "function", "role", "ddl", "misc", "misc_set"}

// AuditClasses resolves a value of pgaudit.log the way pgaudit reads it: a comma separated list, case-insensitive, in order; "all" names every class, "none" empties the
// list, and "-class" takes a class out ("all, -misc" is every class but misc). The result is the classes that remain, in the order of auditClassNames. A setting of a role
// or of a database (ALTER ROLE ... SET pgaudit.log) is not seen by this: only the value that a server has by default is.
func AuditClasses(v string) []string {
	on := map[string]bool{}
	for _, item := range strings.Split(strings.ToLower(v), ",") {
		item = strings.TrimSpace(item)
		switch {
		case item == "":
		case item == "none":
			on = map[string]bool{}
		case item == "all":
			for _, c := range auditClassNames {
				on[c] = true
			}
		case strings.HasPrefix(item, "-"):
			if strings.TrimSpace(item[1:]) == "all" {
				on = map[string]bool{} // "-all" takes every class out, as "none" does
			} else {
				delete(on, strings.TrimSpace(item[1:]))
			}
		default:
			for _, c := range auditClassNames {
				if c == item {
					on[c] = true
				}
			}
		}
	}
	var out []string
	for _, c := range auditClassNames {
		if on[c] {
			out = append(out, c)
		}
	}
	return out
}

// Want is the requirement in words: "= on", "not none", "at most 4".
func (s RequiredSetting) Want() string {
	switch {
	case s.DatabaseName:
		return "the name of a user database that has sharding on"
	case s.AuditList:
		return "a list that names at least one audit class"
	case s.AtMost != nil:
		return fmt.Sprintf("at most %d", *s.AtMost)
	case s.NotValue != "":
		return "not " + s.NotValue
	}
	return "= " + s.Value
}

// Entry is one extension of the registry.
type Entry struct {
	Name    string `yaml:"name" json:"name"`
	Summary string `yaml:"summary" json:"summary"`
	// Description is a short paragraph: what the extension is, what it does and what it needs in KingresDB. ExtensionConflicts are the other entries of the
	// registry that it conflicts or overlaps with (design, "Descriptions and conflicts between extensions"). Both are information only.
	Description        string              `yaml:"description" json:"description"`
	ExtensionConflicts []ExtensionConflict `yaml:"extensionConflicts" json:"extensionConflicts"`
	Status             string              `yaml:"status" json:"status"`
	Classes            []string            `yaml:"classes" json:"classes"`
	Placement          string              `yaml:"placement" json:"placement"`
	Versions           []MajorVersions     `yaml:"versions" json:"versions"`
	Schema             string              `yaml:"schema" json:"schema"`
	TrustedOK          bool                `yaml:"trustedOk" json:"trustedOk"`
	Preload            []string            `yaml:"preload" json:"preload"`
	PreloadRank        int                 `yaml:"preloadRank" json:"preloadRank"`
	NeedsPreload       bool                `yaml:"needsPreload" json:"needsPreload"`
	NeedsWalLevel      string              `yaml:"needsWalLevel" json:"needsWalLevel"`
	WorkerSlots        int                 `yaml:"workerSlots" json:"workerSlots"`
	Requires           []string            `yaml:"requires" json:"requires"`
	Locks              []string            `yaml:"locks" json:"locks"`
	NeedsFree          []string            `yaml:"needsFree" json:"needsFree"`
	Conflicts          []Conflict          `yaml:"conflicts" json:"conflicts"`
	Limits             []string            `yaml:"limits" json:"limits"`
	// Settings are the settings that must have a given value on every server before the extension is switched on.
	Settings []RequiredSetting `yaml:"settings" json:"settings"`
	Reason   string            `yaml:"reason" json:"reason"`
	SQLState string            `yaml:"sqlState" json:"sqlState"`
	Verified *bool             `yaml:"verified" json:"verified"`
	Network  bool              `yaml:"network" json:"network"`
	// AccessMethods are the index access methods that the extension provides and that a distributed or reference table may use (design, class B);
	// DistributionKeys are the types of the extension that may be the distribution column (class A, "distributionKey"); ForwardedSettings are the settings
	// (hnsw.ef_search and the like) that change the answer of a statement and that the sender applies on the remote session for the statement.
	AccessMethods     []string `yaml:"accessMethods" json:"accessMethods"`
	DistributionKeys  []string `yaml:"distributionKeys" json:"distributionKeys"`
	ForwardedSettings []string `yaml:"forwardedSettings" json:"forwardedSettings"`
	// AlsoRefuses are further names that a refused entry refuses: an exact name, or a prefix with a trailing * (citus_*). The escape hatch for unlisted
	// extensions never lets such a name through, so a part of a refused extension (pg_partman_bgw) is refused with it.
	AlsoRefuses []string `yaml:"alsoRefuses" json:"alsoRefuses"`
	// Overlaps is the component of KingresDB that a refused entry duplicates; its reason names it.
	Overlaps string `yaml:"overlaps" json:"overlaps"`
	// Bundled: the extension ships inside the KingresDB package or image. Contrib: it belongs to the PostgreSQL contrib tree, ships with the server
	// package and needs no list of files. TestedVersion is the tested version of the PostgreSQL 18 line. Files lists the files of a bundled entry that is
	// not contrib, per major.
	Bundled       bool          `yaml:"bundled" json:"bundled"`
	Contrib       bool          `yaml:"contrib" json:"contrib"`
	TestedVersion string        `yaml:"testedVersion" json:"testedVersion"`
	Files         []BundledFile `yaml:"files" json:"files"`
	// Package is the optional package (plpython, plperl) that carries the files of the entry, for the console and for the refusal text; empty is the main
	// package. The files of such an entry are not listed with digests (they differ by platform): the package check finds the extension unavailable on a server
	// without the package, and the package set comparison checks that the servers run the same build (phase 16, section 4.4).
	Package string `yaml:"package,omitempty" json:"package,omitempty"`
	// UntrustedLanguage marks an untrusted procedural language: only kingres_admin may switch it on, with a confirmation and a reason, and the install runs as
	// the service role. RevokePublicUsage makes the install revoke USAGE of the language from PUBLIC in every database (the trusted plperl).
	UntrustedLanguage bool `yaml:"untrustedLanguage,omitempty" json:"untrustedLanguage,omitempty"`
	RevokePublicUsage bool `yaml:"revokePublicUsage,omitempty" json:"revokePublicUsage,omitempty"`
}

// OptionalPackages are the optional packages that an entry may name.
var OptionalPackages = []string{"plpython", "plperl"}

// UntrustedLanguageText is the identifier of the confirmation text of an untrusted language (the value of acknowledgeUntrustedLanguage). The words of
// the text are the console's and the guide's; the identifier makes a script confirm the same words.
const UntrustedLanguageText = "untrusted-language-v1"

// PublicUsageText is the identifier of the confirmation text of a trusted language whose USAGE is granted to PUBLIC when it is created (plperl).
const PublicUsageText = "public-usage-language-v1"

// NeedsLanguageConfirmation is the identifier of the confirmation text that an install of the entry needs, "" for an entry that needs none.
func (e Entry) NeedsLanguageConfirmation() string {
	switch {
	case e.UntrustedLanguage:
		return UntrustedLanguageText
	case e.RevokePublicUsage:
		return PublicUsageText
	}
	return ""
}

// IsVerified reports whether the matrix of the entry has passed (the default is true when the file does not say).
func (e Entry) IsVerified() bool { return e.Verified == nil || *e.Verified }

// File is the content of extensions.yaml.
type File struct {
	Revision int     `yaml:"revision" json:"revision"`
	Entries  []Entry `yaml:"entries" json:"entries"`
}

// Colour is the static compatibility of the entry: red for a refused entry or one with a line of the conflict matrix, amber for an entry with a limit or
// one that is only for local tables, green otherwise.
func (e Entry) Colour() string {
	switch {
	case e.Status == StatusRefused || len(e.Conflicts) > 0:
		return ColourRed
	case len(e.Limits) > 0 || e.Status == StatusLocalOnly:
		return ColourAmber
	}
	return ColourGreen
}

// VersionsFor returns the versions of the entry for a PostgreSQL major.
func (e Entry) VersionsFor(major int) (MajorVersions, bool) {
	for _, v := range e.Versions {
		if v.Major == major {
			return v, true
		}
	}
	return MajorVersions{}, false
}

// HasVersion reports whether the registry lists the version for the major.
func (e Entry) HasVersion(major int, version string) bool {
	v, ok := e.VersionsFor(major)
	if !ok {
		return false
	}
	for _, x := range v.Versions {
		if x == version {
			return true
		}
	}
	return false
}

// Installable reports whether kingresd may install the entry as a switch: it is supported or local-only, and not refused.
func (e Entry) Installable() bool { return e.Status != StatusRefused }

// Validate checks the content of the file and returns every problem it finds, in order; an empty list means the file may be generated.
func Validate(f File) []string {
	var p []string
	add := func(format string, a ...any) { p = append(p, fmt.Sprintf(format, a...)) }
	if f.Revision < 1 {
		add("revision must be at least 1")
	}
	seen := map[string]bool{}
	names := map[string]bool{}
	for _, e := range f.Entries {
		names[e.Name] = true
	}
	settingOwner := map[string]string{} // required setting to the entry that lists it
	ranks := map[string]string{}        // library to the entry that gives its rank
	rankOf := map[string]int{}
	for i, e := range f.Entries {
		w := fmt.Sprintf("entry %d (%q)", i, e.Name)
		if !nameRE(e.Name) {
			add("%s: the name is not a valid extension name", w)
		}
		if seen[e.Name] {
			add("%s: the name is listed twice", w)
		}
		seen[e.Name] = true
		if e.Summary == "" {
			add("%s: summary is empty", w)
		}
		if !statuses[e.Status] {
			add("%s: status %q is not supported, local-only or refused", w, e.Status)
		}
		if !placements[e.Placement] {
			add("%s: placement %q is not everywhere, mapGroup or perNode", w, e.Placement)
		}
		if len(e.Classes) == 0 {
			add("%s: classes is empty", w)
		}
		for _, c := range e.Classes {
			if !classes[c] {
				add("%s: class %q is unknown", w, c)
			}
		}
		for _, ft := range append(append([]string{}, e.Locks...), e.NeedsFree...) {
			if !featureKnown(ft) {
				add("%s: feature %q is unknown", w, ft)
			}
		}
		if e.Package != "" {
			ok := false
			for _, p := range OptionalPackages {
				ok = ok || p == e.Package
			}
			if !ok || e.Status == StatusRefused {
				add("%s: package %q is not an optional package of a supported entry", w, e.Package)
			}
		}
		if e.UntrustedLanguage && (e.TrustedOK || e.Package == "" || e.Status != StatusSupported) {
			add("%s: an untrusted language is a supported entry that is not trustedOk and names its package", w)
		}
		if e.RevokePublicUsage && e.Package == "" {
			add("%s: revokePublicUsage belongs to a language of an optional package", w)
		}
		// A trusted extension is made by a role that is not a superuser (a database owner, a role with CREATE on the database); the locks of an entry lock features of
		// the whole database for the cluster, so only a superuser may make one that locks (review of phase 15, L6).
		if e.TrustedOK && len(e.Locks) > 0 {
			add("%s: a trustedOk entry cannot lock features (a role that is not a superuser could lock them for the cluster)", w)
		}
		for _, c := range e.Conflicts {
			if !featureKnown(c.Feature) || c.Text == "" {
				add("%s: a conflict needs a known feature and a text", w)
			}
		}
		for _, r := range e.Requires {
			if !names[r] {
				add("%s: requires %q, which is not an entry", w, r)
			}
		}
		if e.Status == StatusRefused {
			if e.Reason == "" || !strings.HasPrefix(e.SQLState, "KE") {
				add("%s: a refused entry needs a reason and a KE sqlState", w)
			}
			if len(e.Versions) > 0 {
				add("%s: a refused entry lists no versions", w)
			}
		} else {
			if len(e.Versions) == 0 {
				add("%s: no versions", w)
			}
			if e.Status == StatusLocalOnly && e.Reason == "" {
				add("%s: a local-only entry needs a reason", w)
			}
		}
		majors := map[int]bool{}
		for _, v := range e.Versions {
			if majors[v.Major] || v.Major < 18 {
				add("%s: major %d is listed twice or below 18", w, v.Major)
			}
			majors[v.Major] = true
			ok := false
			for _, x := range v.Versions {
				if x == "" || strings.ContainsAny(x, ", \t\"") {
					add("%s: version %q is not valid", w, x)
				}
				if x == v.Default {
					ok = true
				}
			}
			if !ok {
				add("%s: the default %q of major %d is not in its versions", w, v.Default, v.Major)
			}
		}
		for _, s := range e.Settings {
			if o, dup := settingOwner[s.Name]; dup {
				add("%s: the required setting %q is already listed by %s (a setting has one rule)", w, s.Name, o)
			}
			settingOwner[s.Name] = e.Name
			if !settingPrefixOK(e, s.Name) {
				add("%s: the required setting %q does not belong to the extension: its prefix must be the name of the extension or of one of its preload libraries (with or without a leading pg_)", w, s.Name)
			}
			n := 0
			for _, set := range []bool{s.Value != "", s.NotValue != "", s.AtMost != nil, s.AuditList, s.DatabaseName} {
				if set {
					n++
				}
			}
			if !requiredSettingRE.MatchString(s.Name) || n != 1 || s.Why == "" || !printable(s.Why+s.Value+s.NotValue) {
				add("%s: the required setting %q needs a name of the form library.name, exactly one of value, notValue, atMost and auditList, and a reason", w, s.Name)
			}
		}
		validBundle(e, w, add)
		validTableRules(e, w, add)
		validText(e, w, add)
		validAlsoRefuses(e, f.Entries, w, add)
		validRefusedClass(e, w, add)
		if e.NeedsPreload && len(e.Preload) == 0 {
			add("%s: needsPreload without a library", w)
		}
		if len(e.Preload) > 0 && e.PreloadRank < 1 {
			add("%s: a library needs a preloadRank of at least 1", w)
		}
		for _, l := range e.Preload {
			if !libRE(l) {
				add("%s: %q is not a valid library name", w, l)
			}
			if o, dup := ranks[l]; dup {
				add("%s: library %q is already listed by %s", w, l, o)
			}
			ranks[l] = e.Name
			rankOf[l] = e.PreloadRank
		}
		if e.Status == StatusRefused && len(e.Preload) > 0 {
			add("%s: a refused entry cannot name a preload library", w)
		}
	}
	// A rank belongs to one library: two libraries with one rank would make the order depend on the order of the file.
	byRank := map[int]string{}
	libs := make([]string, 0, len(rankOf))
	for l := range rankOf {
		libs = append(libs, l)
	}
	sort.Strings(libs)
	for _, l := range libs {
		if o, dup := byRank[rankOf[l]]; dup {
			p = append(p, fmt.Sprintf("libraries %q and %q have the same preloadRank %d", o, l, rankOf[l]))
		}
		byRank[rankOf[l]] = l
	}
	validConflictsBetween(f, add)
	return p
}

func featureKnown(f string) bool {
	for _, x := range Features {
		if x == f {
			return true
		}
	}
	return false
}

func nameRE(s string) bool {
	if s == "" || len(s) > 63 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

var requiredSettingRE = regexp.MustCompile(`^[a-z][a-z0-9_]*[.][a-z][a-z0-9_]*$`)

func libRE(s string) bool { return nameRE(s) && !strings.Contains(s, "-") }

// Revision identifies the content of a file: the first sixteen hexadecimal characters of the SHA-256 of its canonical JSON form.
func Revision(f File) string {
	b, _ := json.Marshal(f)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// ---------------------------------------------------------------- the embedded registry

// Registry is a loaded registry; the generated file provides the one that kingresd uses.
type Registry struct {
	file     File
	revision string
	byName   map[string]int
}

// New makes a Registry of a file that Validate accepts.
func New(f File) (*Registry, error) {
	if p := Validate(f); len(p) > 0 {
		return nil, fmt.Errorf("extregistry: %s", strings.Join(p, "; "))
	}
	r := &Registry{file: f, revision: Revision(f), byName: map[string]int{}}
	for i, e := range f.Entries {
		r.byName[e.Name] = i
	}
	return r, nil
}

// With returns a registry that has one entry more than r, at the end; the file that results must pass Validate. It is for the tests that need an entry that the
// shipped file does not have (a library to preload that is not in the fixed head).
func (r *Registry) With(e Entry) (*Registry, error) {
	f := File{Revision: r.file.Revision, Entries: append(append([]Entry(nil), r.file.Entries...), e)}
	return New(f)
}

// Default is the registry compiled into kingresd.
func Default() *Registry {
	r, err := New(generated)
	if err != nil {
		panic(err) // the generator refuses such a file, and a test checks the generated one
	}
	return r
}

// Revision is the revision identifier of the registry.
func (r *Registry) Revision() string { return r.revision }

// Entries returns a copy of the entries in the order of the file.
func (r *Registry) Entries() []Entry { return append([]Entry(nil), r.file.Entries...) }

// Lookup returns the entry of a name.
func (r *Registry) Lookup(name string) (Entry, bool) {
	i, ok := r.byName[name]
	if !ok {
		return Entry{}, false
	}
	return r.file.Entries[i], true
}

// SettingNames returns the names of the settings that an entry requires, without duplicates, in the order of the file.
func (r *Registry) SettingNames() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range r.file.Entries {
		for _, s := range e.Settings {
			if !seen[s.Name] {
				seen[s.Name] = true
				out = append(out, s.Name)
			}
		}
	}
	return out
}

// settingPrefixOK says whether the part of a setting name before the dot is the extension, or one of its preload libraries, with or without a leading pg_ (pg_cron
// has the settings cron.*). The name decides what the configuration API may set of what PostgreSQL hides, so an entry cannot name the settings of another library.
func settingPrefixOK(e Entry, name string) bool {
	prefix, _, _ := strings.Cut(name, ".")
	names := append([]string{e.Name}, e.Preload...)
	for _, n := range names {
		if prefix == n || prefix == strings.TrimPrefix(n, "pg_") {
			return true
		}
	}
	return false
}

// BundledSetting returns the rule of a required setting and the name of the entry that lists it, when the entry is supported and bundled (its files ship in
// the package). It is how the configuration policy knows which parameters that PostgreSQL hides from ordinary users (a superuser-only setting of an
// extension) may be set from the console: exactly the settings that a reviewed entry names, with the rule that the entry gives. The name is compared in lower case.
func (r *Registry) BundledSetting(name string) (RequiredSetting, string, bool) {
	name = strings.ToLower(name)
	for _, e := range r.file.Entries {
		if e.Status != StatusSupported || !e.Bundled {
			continue
		}
		for _, s := range e.Settings {
			if s.Name == name {
				return s, e.Name, true
			}
		}
	}
	return RequiredSetting{}, "", false
}

// PreloadEntry returns the entry that owns a preload library.
func (r *Registry) PreloadEntry(lib string) (Entry, bool) {
	for _, e := range r.file.Entries {
		for _, l := range e.Preload {
			if l == lib {
				return e, true
			}
		}
	}
	return Entry{}, false
}

// NeedingLibrary returns the entries that need a library loaded before they can be created.
func (r *Registry) NeedingLibrary(lib string) []Entry {
	var out []Entry
	for _, e := range r.file.Entries {
		if !e.NeedsPreload {
			continue
		}
		for _, l := range e.Preload {
			if l == lib {
				out = append(out, e)
			}
		}
	}
	return out
}

// PreloadLibraries returns every library the registry lets an operator add, in rank order.
func (r *Registry) PreloadLibraries() []string {
	var libs []string
	for _, e := range r.file.Entries {
		if e.Installable() {
			libs = append(libs, e.Preload...)
		}
	}
	return r.sortByRank(libs)
}

func (r *Registry) rank(lib string) int {
	e, _ := r.PreloadEntry(lib)
	return e.PreloadRank
}

func (r *Registry) sortByRank(libs []string) []string {
	out := append([]string(nil), libs...)
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := r.rank(out[i]), r.rank(out[j]); ri != rj {
			return ri < rj
		}
		return out[i] < out[j]
	})
	return out
}

// RefusedBy returns the refused entry that refuses the name: the entry of that name, or one whose alsoRefuses lists it (an exact name or a prefix with a
// trailing *).
func (r *Registry) RefusedBy(name string) (Entry, bool) {
	for _, e := range r.file.Entries {
		if e.Status != StatusRefused {
			continue
		}
		if e.Name == name || matchesAny(e.AlsoRefuses, name) {
			return e, true
		}
	}
	return Entry{}, false
}

func matchesAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if strings.HasSuffix(p, "*") {
			if strings.HasPrefix(name, strings.TrimSuffix(p, "*")) {
				return true
			}
		} else if p == name {
			return true
		}
	}
	return false
}

// identRE accepts a lower-case SQL identifier: the names of access methods and types that the registry puts into SQL text and into a C string.
func identRE(s string) bool {
	if s == "" || len(s) > 63 || !(s[0] >= 'a' && s[0] <= 'z' || s[0] == '_') {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// settingRE accepts the name of a setting that an extension defines: prefix.name, both lower-case identifiers.
func settingRE(s string) bool {
	i := strings.IndexByte(s, '.')
	return i > 0 && identRE(s[:i]) && identRE(s[i+1:])
}

// validTableRules checks the data of the table-level rules of the compatibility classes: a refused entry has none, the names are plain identifiers, and a
// placement that is not "everywhere" cannot own a distribution column type or an access method of a table (design, "Placement").
func validTableRules(e Entry, w string, add func(string, ...any)) {
	if e.Status == StatusRefused && (len(e.AccessMethods) > 0 || len(e.DistributionKeys) > 0 || len(e.ForwardedSettings) > 0) {
		add("%s: a refused entry has no table rules", w)
	}
	if e.Placement != "" && e.Placement != PlacementEverywhere && (len(e.AccessMethods) > 0 || len(e.DistributionKeys) > 0) {
		add("%s: only an everywhere extension can own a distribution column type or an access method of a table", w)
	}
	for _, x := range e.AccessMethods {
		if !identRE(x) {
			add("%s: access method %q is not a plain lower-case identifier", w, x)
		}
	}
	for _, x := range e.DistributionKeys {
		if !identRE(x) {
			add("%s: distribution key type %q is not a plain lower-case identifier", w, x)
		}
	}
	for _, x := range e.ForwardedSettings {
		if !settingRE(x) {
			add("%s: forwarded setting %q is not of the form prefix.name", w, x)
		}
	}
}
