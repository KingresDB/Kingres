// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
)

// The upgrade manifest (design section 5, "An upgrade manifest"; ADR 0039). A release publishes kingres-upgrade-<version>.json, listed in the signed sums, so that
// the signature covers it: the preflight has to know things about the NEW release that the OLD code cannot read from a package. The format is strict and versioned:
// an old program that finds a format version it does not know refuses the manifest and says that the release needs the manual procedure, and a member that this
// version of the format does not have is an error, not ignored.
//
// Placeholder status: the field names and the format version 1 are the design's; the control plane (increment C1) reads the manifest and may add members under a new
// format version.
const (
	// ManifestFormat is the format version this code reads and writes.
	ManifestFormat = 1
	// MaxManifest is the largest manifest that is read.
	MaxManifest = 256 << 10
)

// ManifestName is the file name of the manifest of a release.
func ManifestName(version string) string { return "kingres-upgrade-" + version + ".json" }

// Manifest is the document.
type Manifest struct {
	// Format is the format version of the document.
	Format int `json:"format"`
	// Version is the release version; it must equal the version in the file name.
	Version string `json:"version"`
	// MinFrom is the lowest version that may be upgraded from (P4).
	MinFrom string `json:"min_from"`
	// Packages are the files of the release: for each PostgreSQL major ("pg18", "pg19") and each platform ("deb-amd64" for Ubuntu, "deb12-amd64" and "deb13-amd64" for Debian, "el9-amd64", "el10-amd64", "fc44-amd64", "fc45-amd64"; the family and the architecture, so that a release that builds another architecture can say which package a server needs) the main package,
	// the optional packages and the system packages the release needs.
	Packages map[string]map[string]ManifestPlatform `json:"packages"`
	// SysdbVersion is the schema version of the system database that the release migrates to.
	SysdbVersion int `json:"sysdb_version"`
	// InternalVersion is the version of the internal API; a release that changes it is not upgraded rolling.
	InternalVersion string `json:"internal_version"`
	// Extensions says, for each extension of the release, its default version and the first version it updates from.
	Extensions map[string]ManifestExtension `json:"extensions"`
	// RoutingSettings are the settings that the run switches off (the list is the release's, not a constant of the task).
	RoutingSettings []string `json:"routing_settings"`
	// PreloadChanges says that the preload list changes. It is checked at release time against the previous release.
	PreloadChanges bool `json:"preload_changes"`
	// ConffileChanges are the keys of kingresd.json that are removed, renamed or new and mandatory.
	ConffileChanges ManifestConffile `json:"conffile_changes"`
	// NotesURL is a link to the notes.
	NotesURL string `json:"notes_url"`
	// BuildCommit is the commit the release was built from (a lowercase hex id of 7 to 64 characters). Optional: a manifest without it is valid, and nothing reads it yet. The release after the one that ships the
	// image run of the upgrade writes it, and the step that waits for a server checks it then (design kubernetes-upgrade-image-run.md, Q3); the parsers accept it first so that an older reader does not refuse that release.
	BuildCommit *string `json:"build_commit,omitempty"`
}

// ManifestPlatform is what a platform of a major installs.
type ManifestPlatform struct {
	Main     string   `json:"main"`
	Optional []string `json:"optional,omitempty"`
	System   []string `json:"system,omitempty"`
}

// ManifestExtension is one extension of the release.
type ManifestExtension struct {
	DefaultVersion string `json:"default_version"`
	UpdatesFrom    string `json:"updates_from"`
}

// ManifestConffile lists the changes of the configuration file between releases.
type ManifestConffile struct {
	Removed      []string          `json:"removed"`
	Renamed      map[string]string `json:"renamed"`
	NewMandatory []string          `json:"new_mandatory"`
}

// Errors of the manifest.
var (
	ErrManifestFormat = errors.New("the manifest has a format version this program does not know: the release needs the manual procedure")
	ErrManifest       = errors.New("the upgrade manifest is not valid")
)

var (
	manVersionRE  = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})\.(0|[1-9][0-9]{0,3})$`)
	manNameRE     = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,63}$`)
	manPlatformRE = regexp.MustCompile(`^(deb|deb[1-9][0-9]{0,2}|(el|fc)[0-9]{1,3})-amd64$`)
	manExtVerRE   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,31}$`)
	manInternalRE = regexp.MustCompile(`^[0-9]{1,4}$`)
	manCommitRE   = regexp.MustCompile(`^[0-9a-f]{7,64}$`)
	manKeyRE      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]{0,63}$`)
	manPkgRE      = regexp.MustCompile(`^[a-z][a-z0-9+.-]{0,63}$`)
)

func manErr(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrManifest, fmt.Sprintf(format, a...))
}

func parseThree(s string) (Version, bool) {
	m := manVersionRE.FindStringSubmatch(s)
	if m == nil {
		return Version{}, false
	}
	a, _ := strconv.Atoi(m[1])
	b, _ := strconv.Atoi(m[2])
	c, _ := strconv.Atoi(m[3])
	return Version{Major: a, Minor: b, Patch: c}, true
}

func less(a, b Version) bool {
	if a.Major != b.Major {
		return a.Major < b.Major
	}
	if a.Minor != b.Minor {
		return a.Minor < b.Minor
	}
	return a.Patch < b.Patch
}

// Validate checks every member. The check is the whole contract of the format: a manifest that passes it can be used by the preflight without further checks of its
// shape.
func (m Manifest) Validate() error {
	if m.Format != ManifestFormat {
		return ErrManifestFormat
	}
	if m.BuildCommit != nil && !manCommitRE.MatchString(*m.BuildCommit) {
		return manErr("build_commit %q is not a lowercase hex commit id of 7 to 64 characters", *m.BuildCommit)
	}
	ver, ok := parseThree(m.Version)
	if !ok {
		return manErr("version %q is not three numbers", m.Version)
	}
	from, ok := parseThree(m.MinFrom)
	if !ok {
		return manErr("min_from %q is not three numbers", m.MinFrom)
	}
	if !less(from, ver) {
		return manErr("min_from %s is not lower than the version %s", m.MinFrom, m.Version)
	}
	if m.SysdbVersion < 1 || m.SysdbVersion > 100000 {
		return manErr("sysdb_version %d is not between 1 and 100000", m.SysdbVersion)
	}
	if !manInternalRE.MatchString(m.InternalVersion) {
		return manErr("internal_version %q is not a number of at most four digits", m.InternalVersion)
	}
	if len(m.Packages) == 0 || len(m.Packages) > 2 {
		return manErr("packages has %d majors, expected one or two", len(m.Packages))
	}
	for major, plats := range m.Packages {
		if major != "pg18" && major != "pg19" {
			return manErr("package major %q is not pg18 or pg19", major)
		}
		if len(plats) == 0 || len(plats) > 16 {
			return manErr("%s has %d platforms", major, len(plats))
		}
		for plat, p := range plats {
			if !manPlatformRE.MatchString(plat) {
				return manErr("platform %q is not deb, deb<N>, el<N> or fc<N>", plat)
			}
			if err := checkPlatform(m.Version, major, plat, p); err != nil {
				return err
			}
		}
	}
	if len(m.Extensions) == 0 || len(m.Extensions) > 64 {
		return manErr("extensions has %d entries", len(m.Extensions))
	}
	for name, e := range m.Extensions {
		if !manNameRE.MatchString(name) || !manExtVerRE.MatchString(e.DefaultVersion) || !manExtVerRE.MatchString(e.UpdatesFrom) {
			return manErr("extension %q has a name or a version that is not valid", name)
		}
	}
	if err := checkNames("routing_settings", m.RoutingSettings, manNameRE, 64); err != nil {
		return err
	}
	if err := checkNames("conffile_changes.removed", m.ConffileChanges.Removed, manKeyRE, 64); err != nil {
		return err
	}
	if err := checkNames("conffile_changes.new_mandatory", m.ConffileChanges.NewMandatory, manKeyRE, 64); err != nil {
		return err
	}
	if len(m.ConffileChanges.Renamed) > 64 {
		return manErr("conffile_changes.renamed has %d entries", len(m.ConffileChanges.Renamed))
	}
	for from, to := range m.ConffileChanges.Renamed {
		if !manKeyRE.MatchString(from) || !manKeyRE.MatchString(to) || from == to {
			return manErr("conffile_changes.renamed %q to %q is not valid", from, to)
		}
	}
	if len(m.NotesURL) > 256 || !strings.HasPrefix(m.NotesURL, "https://") || strings.ContainsAny(m.NotesURL, " \t\r\n\x00\"<>") {
		return manErr("notes_url is not an https address")
	}
	return nil
}

func checkNames(what string, list []string, re *regexp.Regexp, max int) error {
	if len(list) > max {
		return manErr("%s has %d entries", what, len(list))
	}
	seen := map[string]bool{}
	for _, s := range list {
		if !re.MatchString(s) || seen[s] {
			return manErr("%s: %q is not valid or is listed twice", what, s)
		}
		seen[s] = true
	}
	return nil
}

// checkPlatform checks the file names of one platform of one major: every file is a package of this release, of the major and of the platform, the main one is a main
// package, the optional ones are optional packages, none is listed twice.
func checkPlatform(version, major, plat string, p ManifestPlatform) error {
	if len(p.Optional) > MaxFilesPerSet-1 {
		return manErr("%s %s has %d optional packages", major, plat, len(p.Optional))
	}
	seen := map[string]bool{}
	check := func(name string, wantMain bool) error {
		var pkg Pkg
		var err error
		family := strings.TrimSuffix(plat, "-amd64")
		if strings.HasPrefix(family, "deb") {
			pkg, err = ParseDebName(name)
		} else {
			pkg, err = ParseRPMName(name)
		}
		switch {
		case err != nil:
			return manErr("%s %s: %q is not a package file of this platform", major, plat, name)
		case "pg"+strconv.Itoa(pkg.Major) != major:
			return manErr("%s %s: %q is of another major", major, plat, name)
		case pkg.Version.String() != version:
			return manErr("%s %s: %q is not of version %s", major, plat, name, version)
		case family != debFamily(pkg) && strings.HasPrefix(family, "deb"):
			return manErr("%s %s: %q is of another target", major, plat, name)
		case !strings.HasPrefix(family, "deb") && strings.TrimPrefix(pkg.Dist, ".") != family:
			return manErr("%s %s: %q is of another target", major, plat, name)
		case (pkg.Part == "") != wantMain:
			return manErr("%s %s: %q is in the wrong list (main or optional)", major, plat, name)
		case seen[name]:
			return manErr("%s %s: %q is listed twice", major, plat, name)
		}
		seen[name] = true
		return nil
	}
	if err := check(p.Main, true); err != nil {
		return err
	}
	for _, o := range p.Optional {
		if err := check(o, false); err != nil {
			return err
		}
	}
	for _, s := range p.System {
		if !manPkgRE.MatchString(s) {
			return manErr("%s %s: the system package %q is not valid", major, plat, s)
		}
	}
	if len(p.System) > 64 {
		return manErr("%s %s: %d system packages", major, plat, len(p.System))
	}
	return nil
}

// MaxFilesPerSet is the most files the helper takes in one set (the main package and seven optional ones).
const MaxFilesPerSet = 8

// ParseManifest reads a manifest. The format version is read first, so that a document of a format this program does not know is told apart from a broken one;
// then the document is decoded strictly (no unknown member, no second document) and validated.
func ParseManifest(data []byte) (Manifest, error) {
	var m Manifest
	if len(data) > MaxManifest {
		return m, manErr("the manifest is larger than %d bytes", MaxManifest)
	}
	var head struct {
		Format *int `json:"format"`
	}
	if err := json.Unmarshal(data, &head); err != nil || head.Format == nil {
		return m, manErr("not a JSON object with a format member")
	}
	if *head.Format != ManifestFormat {
		return m, ErrManifestFormat
	}
	// a JSON null is not an absent member: build_commit is a commit id or it is not there
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(data, &probe); err == nil {
		if raw, ok := probe["build_commit"]; ok && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return Manifest{}, manErr("build_commit is null: leave the member out, or give a commit id")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return Manifest{}, manErr("%v", err)
	}
	if dec.More() {
		return Manifest{}, manErr("more than one document")
	}
	if err := m.Validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// Marshal writes the manifest as the release tool publishes it: validated, indented, keys sorted (maps are sorted by encoding/json; the lists are kept as given),
// one trailing newline. The same manifest always gives the same bytes.
func (m Manifest) Marshal() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// CheckAgainstSums checks a manifest against the signed sums it is listed in: the sums list it under the name of its version (so the signature covers it and its version
// is the one of the file name), the hash is the one of these bytes, and every package file it names is listed too.
func CheckAgainstSums(m Manifest, data []byte, sums []release.Entry) error {
	e, ok := release.Find(sums, ManifestName(m.Version))
	if !ok {
		return manErr("the signed sums do not list %s", ManifestName(m.Version))
	}
	if e.Hash != sha256.Sum256(data) {
		return manErr("the manifest is not the file that the signed sums list")
	}
	var names []string
	for _, plats := range m.Packages {
		for _, p := range plats {
			names = append(names, p.Main)
			names = append(names, p.Optional...)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		if _, ok := release.Find(sums, n); !ok {
			return manErr("the manifest names %s, which the signed sums do not list", n)
		}
	}
	return nil
}

// debFamily is the platform family of a Debian package file: "deb" for the Ubuntu package (no suffix) and "deb12" or "deb13" for a package of a Debian target (the
// suffix +deb12, ADR 0076).
func debFamily(p Pkg) string {
	if p.Dist == "" {
		return "deb"
	}
	return strings.TrimPrefix(p.Dist, "+")
}
