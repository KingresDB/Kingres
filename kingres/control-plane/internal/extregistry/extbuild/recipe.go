// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

// Command extbuild is the helper of kingres/packaging/extensions/build-extension.sh: it reads and checks the source and the recipe of a bundled
// extension (kingres/extensions/<name>/source.yaml and recipe.yaml), checks a downloaded source, writes the SBOM, lists the built files with their SHA-256
// for the registry, and computes the ABI digest of an installation of KingresDB (the layout of the structs that extensions see).
// The recipe format is described in kingres/docs/dev/building-extensions.md.
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Source is one upstream release of an extension, for the PostgreSQL majors it lists.
type Source struct {
	Majors []int `yaml:"majors"`
	// Version is the upstream release (the tag without its prefix).
	Version string `yaml:"version"`
	// ControlVersion is default_version of the control file of that release: the version that pg_extension shows and that the registry lists.
	ControlVersion string `yaml:"controlVersion"`
	URL            string `yaml:"url"`
	SHA256         string `yaml:"sha256"`
	// Commit is the git commit that the archive was made from; a git archive says it in its header, and the build compares.
	Commit string `yaml:"commit"`
	// Strip is the number of leading directory names of the archive that are removed (GitHub archives have one).
	Strip int `yaml:"strip"`
	// Signature says how the authenticity of the source is checked beyond the digest: "none: <reason>" when upstream publishes no signature, or
	// "<scheme>: <fingerprint>".
	Signature string `yaml:"signature"`
}

// SourceFile is kingres/extensions/<name>/source.yaml.
type SourceFile struct {
	Name     string   `yaml:"name"`
	License  string   `yaml:"license"`
	Homepage string   `yaml:"homepage"`
	Sources  []Source `yaml:"sources"`
}

// Test says how the build runs the regression tests of the extension.
type Test struct {
	// Installcheck: run "make installcheck" of the extension against a throw-away server of the same installation.
	Installcheck bool `yaml:"installcheck"`
	// Preload is the shared_preload_libraries of that server.
	Preload []string `yaml:"preload"`
	// Config are lines of postgresql.conf of that server (name = value).
	Config []string `yaml:"config"`
	// Database is the database the regression tests run in when it is not contrib_regression (an extension whose tests need a particular database).
	Database string `yaml:"database"`
	// Skip lists regress tests that are not run, with the reason.
	Skip []Skip `yaml:"skip"`
}

// Skip is a regress test that is not run, with the reason.
type Skip struct {
	Test   string `yaml:"test"`
	Reason string `yaml:"reason"`
}

// Recipe is kingres/extensions/<name>/recipe.yaml.
type Recipe struct {
	Name string `yaml:"name"`
	// Extension is the name of the extension as pg_extension spells it (the base name of the control file).
	Extension string `yaml:"extension"`
	// Build is the build system: pgxs.
	Build string `yaml:"build"`
	// MakeVars are variables that the build passes to make on the command line (OPTFLAGS="" for pgvector: no -march=native).
	MakeVars map[string]string `yaml:"makeVars"`
	// Libraries are the shared libraries the build installs into the library directory, without ".so".
	Libraries []string `yaml:"libraries"`
	// Files are the files that ship in the extension's folder (the library files are added from Libraries): names or patterns (path.Match) of the files
	// that make install puts into the extension directory. ${VERSION} and ${CONTROL_VERSION} are replaced.
	Files []string `yaml:"files"`
	// Omit lists files that make install installs and that do not ship, with the reason of each.
	Omit []Omit `yaml:"omit"`
	// NeededLibraries are the shared libraries that the built library may depend on (DT_NEEDED); another one fails the build.
	NeededLibraries []string `yaml:"neededLibraries"`
	// LicenseFiles are files of the source tree that travel with the binaries.
	LicenseFiles []string `yaml:"licenseFiles"`
	Tests        Test     `yaml:"tests"`
	// Matrix is the id of the test matrix of the registry entry.
	Matrix string `yaml:"matrix"`
}

// Omit is a pattern of installed files that are not shipped.
type Omit struct {
	Pattern string `yaml:"pattern"`
	Reason  string `yaml:"reason"`
}

var (
	nameRE    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	versionRE = regexp.MustCompile(`^[0-9][0-9A-Za-z._+-]{0,30}$`)
	sha256RE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	commitRE  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// fileRE is a file name or a pattern of one: no directory, no leading dot, characters that are safe in a shell and in a path.
	fileRE   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.${}*?-]{0,100}$`)
	libRE    = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	soRE     = regexp.MustCompile(`^lib[A-Za-z0-9_+.-]{1,60}\.so(\.[0-9]+)*$`)
	makeKey  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,30}$`)
	makeVal  = regexp.MustCompile(`^[A-Za-z0-9_=./+, ${}-]{0,100}$`)
	confRE   = regexp.MustCompile(`^[a-z_][a-z0-9_.]{0,63} = [A-Za-z0-9_.,'/ -]{0,100}$`)
	urlRE    = regexp.MustCompile(`^https://([a-z0-9.-]+)/[A-Za-z0-9._~/+-]{1,200}$`)
	reasonRE = regexp.MustCompile(`^[ -~]{8,300}$`)
	matrixRE = regexp.MustCompile(`^ext-[a-z0-9_-]{1,40}$`)
)

// AllowedHosts are the hosts a source may be fetched from: the official release locations of the projects that the registry lists. A new host is a reviewed change
// of this list.
var AllowedHosts = []string{"github.com", "api.pgxn.org", "ftp.postgresql.org"}

// AllowedLicenses are the licences (SPDX identifiers) that may be bundled in the main package: permissive licences that allow distribution next to the AGPL
// code of KingresDB. A copyleft or source-available licence is not bundled (PostGIS, GPL, is a separate package by decision of the owner).
var AllowedLicenses = []string{"PostgreSQL", "MIT", "BSD-2-Clause", "BSD-3-Clause", "ISC", "Apache-2.0", "Zlib"}

// LoadSource reads and checks source.yaml (strict: an unknown field is an error).
func LoadSource(path string) (SourceFile, error) {
	var s SourceFile
	if err := decode(path, &s); err != nil {
		return s, err
	}
	return s, s.Validate()
}

// LoadRecipe reads and checks recipe.yaml.
func LoadRecipe(path string) (Recipe, error) {
	var r Recipe
	if err := decode(path, &r); err != nil {
		return r, err
	}
	return r, r.Validate()
}

func decode(path string, v any) error {
	raw, err := os.ReadFile(path) //nolint:gosec // a path given on the command line
	if err != nil {
		return err
	}
	d := yaml.NewDecoder(bytes.NewReader(raw))
	d.KnownFields(true)
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func in(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Validate checks the source file: pinned exact versions, an official HTTPS URL, a SHA-256 and a commit, one source per major, an allowed licence.
func (s SourceFile) Validate() error {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }
	if !nameRE.MatchString(s.Name) {
		add("name %q is not a valid name", s.Name)
	}
	switch {
	case s.License == "":
		add("license is empty: a recipe without a licence is refused")
	case !in(AllowedLicenses, s.License):
		add("license %q is not one that the main package may carry (%s)", s.License, strings.Join(AllowedLicenses, ", "))
	}
	if !urlRE.MatchString(s.Homepage) {
		add("homepage %q is not an https URL", s.Homepage)
	}
	if len(s.Sources) == 0 {
		add("no sources")
	}
	seen := map[int]bool{}
	for i, x := range s.Sources {
		w := fmt.Sprintf("sources[%d]", i)
		if len(x.Majors) == 0 {
			add("%s: no majors", w)
		}
		for _, m := range x.Majors {
			if m < 18 || seen[m] {
				add("%s: major %d is below 18 or listed twice", w, m)
			}
			seen[m] = true
		}
		if !versionRE.MatchString(x.Version) {
			add("%s: version %q is not an exact release", w, x.Version)
		}
		if !versionRE.MatchString(x.ControlVersion) {
			add("%s: controlVersion %q is not valid", w, x.ControlVersion)
		}
		m := urlRE.FindStringSubmatch(x.URL)
		switch {
		case m == nil:
			add("%s: url %q must be https, with no query and no fragment", w, x.URL)
		case !in(AllowedHosts, m[1]):
			add("%s: host %q is not one of the official hosts %s", w, m[1], strings.Join(AllowedHosts, ", "))
		case !strings.Contains(x.URL, x.Version):
			add("%s: the url does not contain the version %s", w, x.Version)
		}
		if !sha256RE.MatchString(x.SHA256) {
			add("%s: sha256 must be 64 lower-case hexadecimal characters", w)
		}
		if !commitRE.MatchString(x.Commit) {
			add("%s: commit must be 40 lower-case hexadecimal characters", w)
		}
		if x.Strip < 0 || x.Strip > 3 {
			add("%s: strip must be 0 to 3", w)
		}
		if !(strings.HasPrefix(x.Signature, "none: ") && reasonRE.MatchString(strings.TrimPrefix(x.Signature, "none: "))) &&
			!strings.HasPrefix(x.Signature, "gpg: ") && !strings.HasPrefix(x.Signature, "tag: ") {
			add("%s: signature says how the source is authenticated: \"none: <why>\", \"gpg: <fingerprint>\" or \"tag: <fingerprint>\"", w)
		}
	}
	if len(p) > 0 {
		return fmt.Errorf("source.yaml of %s: %s", s.Name, strings.Join(p, "; "))
	}
	return nil
}

// For returns the source of a major.
func (s SourceFile) For(major int) (Source, bool) {
	for _, x := range s.Sources {
		for _, m := range x.Majors {
			if m == major {
				return x, true
			}
		}
	}
	return Source{}, false
}

// Validate checks the recipe.
func (r Recipe) Validate() error {
	var p []string
	add := func(f string, a ...any) { p = append(p, fmt.Sprintf(f, a...)) }
	if !nameRE.MatchString(r.Name) {
		add("name %q is not valid", r.Name)
	}
	if !nameRE.MatchString(r.Extension) {
		add("extension %q is not valid", r.Extension)
	}
	if r.Build != "pgxs" {
		add("build %q is not supported (pgxs)", r.Build)
	}
	for k, v := range r.MakeVars {
		if !makeKey.MatchString(k) || !makeVal.MatchString(v) || strings.ContainsAny(strings.ReplaceAll(v, "${PREFIX}", ""), "${}") {
			add("makeVars %q=%q has a character that is not allowed", k, v)
		}
	}
	if len(r.Libraries) == 0 {
		add("libraries is empty (an extension without a library is a contrib extension and has no recipe of this kind)")
	}
	for _, l := range r.Libraries {
		if !libRE.MatchString(l) {
			add("library %q is not valid", l)
		}
	}
	if len(r.Files) == 0 {
		add("files is empty")
	}
	for _, f := range r.Files {
		if !fileRE.MatchString(f) {
			add("file %q is not a plain file name or pattern", f)
		}
	}
	if !in(r.Files, r.Extension+".control") {
		add("files must list %s.control", r.Extension)
	}
	for _, o := range r.Omit {
		if !fileRE.MatchString(o.Pattern) || !reasonRE.MatchString(o.Reason) {
			add("omit %q needs a plain pattern and a reason of 8 to 300 printable characters", o.Pattern)
		}
	}
	if len(r.NeededLibraries) == 0 {
		add("neededLibraries is empty (say at least libc.so.6)")
	}
	for _, l := range r.NeededLibraries {
		if !soRE.MatchString(l) && l != "libc.so.6" {
			add("neededLibraries %q is not a shared library name", l)
		}
	}
	if len(r.LicenseFiles) == 0 {
		add("licenseFiles is empty: the licence text must travel with the binaries")
	}
	for _, f := range r.LicenseFiles {
		if !fileRE.MatchString(f) || strings.ContainsAny(f, "*?") {
			add("licenseFiles %q is not a plain file name", f)
		}
	}
	for _, l := range r.Tests.Preload {
		if !libRE.MatchString(l) {
			add("tests.preload %q is not valid", l)
		}
	}
	for _, c := range r.Tests.Config {
		if !confRE.MatchString(c) {
			add("tests.config %q is not \"name = value\"", c)
		}
	}
	if r.Tests.Database != "" && !nameRE.MatchString(r.Tests.Database) {
		add("tests.database %q is not valid", r.Tests.Database)
	}
	for _, s := range r.Tests.Skip {
		if !nameRE.MatchString(strings.ReplaceAll(s.Test, "-", "_")) || !reasonRE.MatchString(s.Reason) {
			add("tests.skip %q needs a test name and a reason", s.Test)
		}
	}
	if !r.Tests.Installcheck {
		add("tests.installcheck is false: a bundled extension runs its regression tests in the build")
	}
	if !matrixRE.MatchString(r.Matrix) {
		add("matrix %q must be ext-<name>", r.Matrix)
	}
	if len(p) > 0 {
		return fmt.Errorf("recipe.yaml of %s: %s", r.Name, strings.Join(p, "; "))
	}
	return nil
}

// Expand replaces ${VERSION} and ${CONTROL_VERSION} in a file pattern.
func Expand(pattern string, s Source) string {
	return strings.NewReplacer("${VERSION}", s.Version, "${CONTROL_VERSION}", s.ControlVersion).Replace(pattern)
}

// LoadDir reads the two files of the folder of an extension and checks that they agree.
func LoadDir(dir string) (SourceFile, Recipe, error) {
	s, err := LoadSource(filepath.Join(dir, "source.yaml"))
	if err != nil {
		return s, Recipe{}, err
	}
	r, err := LoadRecipe(filepath.Join(dir, "recipe.yaml"))
	if err != nil {
		return s, r, err
	}
	if s.Name != r.Name || filepath.Base(filepath.Clean(dir)) != r.Name {
		return s, r, fmt.Errorf("the folder %s, source.yaml (%s) and recipe.yaml (%s) must have one name", dir, s.Name, r.Name)
	}
	if _, err := os.Stat(filepath.Join(dir, "NOTICE")); err != nil {
		return s, r, fmt.Errorf("%s has no NOTICE file", dir)
	}
	return s, r, nil
}

// shq quotes a value for a POSIX shell with single quotes.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Vars renders the recipe of one major as assignments for the build script (to be evaluated by a POSIX shell). Every value passed the checks above, and is quoted.
func Vars(s SourceFile, r Recipe, major int) (string, error) {
	src, ok := s.For(major)
	if !ok {
		return "", fmt.Errorf("%s has no source for PostgreSQL %d", s.Name, major)
	}
	var b strings.Builder
	set := func(k, v string) { fmt.Fprintf(&b, "%s=%s\n", k, shq(v)) }
	arr := func(k string, l []string) {
		q := make([]string, len(l))
		for i, x := range l {
			q[i] = shq(x)
		}
		fmt.Fprintf(&b, "%s=(%s)\n", k, strings.Join(q, " "))
	}
	set("X_NAME", r.Name)
	set("X_EXTENSION", r.Extension)
	set("X_VERSION", src.Version)
	set("X_CONTROL_VERSION", src.ControlVersion)
	set("X_URL", src.URL)
	set("X_SHA256", src.SHA256)
	set("X_COMMIT", src.Commit)
	set("X_STRIP", fmt.Sprint(src.Strip))
	set("X_LICENSE", s.License)
	set("X_SIGNATURE", src.Signature)
	set("X_MATRIX", r.Matrix)
	keys := make([]string, 0, len(r.MakeVars))
	for k := range r.MakeVars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	mv := make([]string, 0, len(keys))
	for _, k := range keys {
		mv = append(mv, k+"="+r.MakeVars[k])
	}
	arr("X_MAKE_VARS", mv)
	arr("X_LIBRARIES", r.Libraries)
	files := make([]string, len(r.Files))
	for i, f := range r.Files {
		files[i] = Expand(f, src)
	}
	arr("X_FILES", files)
	omit := make([]string, len(r.Omit))
	for i, o := range r.Omit {
		omit[i] = Expand(o.Pattern, src)
	}
	arr("X_OMIT", omit)
	arr("X_NEEDED", r.NeededLibraries)
	arr("X_LICENSE_FILES", r.LicenseFiles)
	arr("X_TEST_PRELOAD", r.Tests.Preload)
	arr("X_TEST_CONFIG", r.Tests.Config)
	set("X_TEST_DATABASE", r.Tests.Database)
	skip := make([]string, len(r.Tests.Skip))
	for i, k := range r.Tests.Skip {
		skip[i] = k.Test
	}
	arr("X_TEST_SKIP", skip)
	return b.String(), nil
}
