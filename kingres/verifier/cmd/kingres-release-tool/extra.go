// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

// The commands of the release side of the upgrade from the console (phase 19, increment R1; ADR 0038 and 0039): the statements about keys, the upgrade manifest and the
// checks that the release script makes of both.

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/upgrade"
)

// multi is a flag that can be given more than once.
type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(s string) error { *m = append(*m, s); return nil }

// fpOf is the fingerprint that the project publishes for a key: the SHA-256 of the public key, in lower case hex.
func fpOf(priv ed25519.PrivateKey) string {
	sum := sha256.Sum256(priv.Public().(ed25519.PublicKey))
	return hex.EncodeToString(sum[:])
}

var dateRE = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

// validity reads --created and --days: a statement is valid from created for days (at most upgrade.MaxStatementDays).
func validity(created string, days int, now time.Time) (time.Time, time.Time, error) {
	c := now.UTC().Truncate(24 * time.Hour)
	if created != "" {
		if !dateRE.MatchString(created) {
			return c, c, errors.New("--created is a date YYYY-MM-DD")
		}
		t, err := time.Parse("2006-01-02", created)
		if err != nil {
			return c, c, errors.New("--created is not a date")
		}
		c = t
	}
	if days < 1 || days > upgrade.MaxStatementDays {
		return c, c, fmt.Errorf("--days is between 1 and %d (the helper refuses a longer statement)", upgrade.MaxStatementDays)
	}
	return c, c.AddDate(0, 0, days), nil
}

// endorse makes the statement by which the key of --key-file endorses another key. A server trusts the key after an administrator submits both; the statement is
// valid for at most 400 days, so an old one cannot be replayed for ever.
func endorse(args []string) error {
	fs := flags("endorse")
	kf := fs.String("key-file", "", "the signing key file (a key that servers trust)")
	ks := fs.String("key-string", "", "the key string of the key to endorse")
	created := fs.String("created", "", "first day, YYYY-MM-DD (default today, UTC)")
	days := fs.Int("days", 365, "how many days the statement is valid")
	out := fs.String("out", "", "statement file to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ks == "" || *out == "" || fs.NArg() != 0 {
		return errors.New("endorse needs --key-file, --key-string and --out")
	}
	priv, err := readKey(*kf)
	if err != nil {
		return err
	}
	next, err := upgrade.ParseKeyString(*ks)
	if err != nil {
		return err
	}
	if upgrade.Fingerprint(next) == fpOf(priv) {
		return errors.New("a key does not endorse itself")
	}
	c, n, err := validity(*created, *days, time.Now())
	if err != nil {
		return err
	}
	note, err := upgrade.SignEndorsement(priv, next, c, n)
	if err != nil {
		return err
	}
	return writeNew(*out, note)
}

// retire makes the statement by which the key of --key-file retires another key.
func retire(args []string) error {
	fs := flags("retire")
	kf := fs.String("key-file", "", "the signing key file (a key that servers trust, other than the one that is retired)")
	fp := fs.String("fingerprint", "", "the fingerprint of the key to retire")
	created := fs.String("created", "", "first day, YYYY-MM-DD (default today, UTC)")
	days := fs.Int("days", 365, "how many days the statement is valid")
	out := fs.String("out", "", "statement file to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *fp == "" || *out == "" || fs.NArg() != 0 {
		return errors.New("retire needs --key-file, --fingerprint and --out")
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(*fp) {
		return errors.New("--fingerprint is 64 lower case hexadecimal digits")
	}
	priv, err := readKey(*kf)
	if err != nil {
		return err
	}
	if *fp == fpOf(priv) {
		return errors.New("a key cannot retire itself: another trusted key signs the retirement")
	}
	c, n, err := validity(*created, *days, time.Now())
	if err != nil {
		return err
	}
	note, err := upgrade.SignRetirement(priv, *fp, c, n)
	if err != nil {
		return err
	}
	return writeNew(*out, note)
}

// manifest writes the upgrade manifest of a release. The file of --in holds what a person decides for the release (min_from, the extensions, the routing settings, the
// changes of the configuration file, the notes address, the system packages of each platform); the tool fills in what is a fact of the tree and of the files
// (the version, the packages by major and platform, the schema version, the internal version, the preload flag) and refuses an --in that already says them.
func manifest(args []string) error {
	fs := flags("manifest")
	in := fs.String("in", "", "the hand written part of the manifest (JSON)")
	out := fs.String("out", "", "manifest file to write")
	version := fs.String("version", "", "the release version")
	sysdb := fs.Int("sysdb-version", 0, "the schema version of the system database (the highest migration of the tree)")
	internal := fs.String("internal-version", "", "the version of the internal API (internalapi.Version)")
	preload := fs.String("preload-changes", "", "true or false: the preload list differs from the previous release")
	contrib := fs.String("contrib", "", "the contrib directory of the tree: the default_version of every kingres_* extension of --in is compared with its .control file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *in == "" || *out == "" || *version == "" || *internal == "" || (*preload != "true" && *preload != "false") || fs.NArg() == 0 {
		return errors.New("manifest needs --in, --out, --version, --sysdb-version, --internal-version, --preload-changes true|false and the package files")
	}
	raw, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	var m upgrade.Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return fmt.Errorf("%s: %v", *in, err)
	}
	if dec.More() {
		return fmt.Errorf("%s: more than one document", *in)
	}
	if m.Version != "" || m.SysdbVersion != 0 || m.InternalVersion != "" || m.PreloadChanges {
		return fmt.Errorf("%s says the version, the schema version, the internal version or the preload flag: the release fills them in from the tree", *in)
	}
	system := map[string]map[string][]string{}
	for major, plats := range m.Packages {
		for plat, p := range plats {
			if p.Main != "" || len(p.Optional) != 0 {
				return fmt.Errorf("%s names package files under %s %s: the release fills them in from the files", *in, major, plat)
			}
			if system[major] == nil {
				system[major] = map[string][]string{}
			}
			system[major][plat] = p.System
		}
	}
	if *contrib != "" {
		if err := checkControlFiles(*contrib, m.Extensions); err != nil {
			return err
		}
	}
	m.Format, m.Version, m.SysdbVersion, m.InternalVersion, m.PreloadChanges = upgrade.ManifestFormat, *version, *sysdb, *internal, *preload == "true"
	m.Packages = map[string]map[string]upgrade.ManifestPlatform{}
	for _, f := range fs.Args() {
		name := filepath.Base(f)
		var pkg upgrade.Pkg
		var perr error
		plat := "deb-amd64"
		if strings.HasSuffix(name, ".rpm") {
			pkg, perr = upgrade.ParseRPMName(name)
			plat = strings.TrimPrefix(pkg.Dist, ".") + "-amd64"
		} else {
			pkg, perr = upgrade.ParseDebName(name)
			if perr == nil && pkg.Dist != "" {
				plat = strings.TrimPrefix(pkg.Dist, "+") + "-amd64" // a Debian 12 or 13 package: deb12-amd64, deb13-amd64 (ADR 0076)
			}
		}
		if perr != nil {
			return fmt.Errorf("%s is not a package file of the product", name)
		}
		major := "pg" + strconv.Itoa(pkg.Major)
		if m.Packages[major] == nil {
			m.Packages[major] = map[string]upgrade.ManifestPlatform{}
		}
		p := m.Packages[major][plat]
		if pkg.Part == "" {
			if p.Main != "" {
				return fmt.Errorf("two main packages for %s %s: %s and %s", major, plat, p.Main, name)
			}
			p.Main = name
		} else {
			p.Optional = append(p.Optional, name)
		}
		m.Packages[major][plat] = p
	}
	for major, plats := range m.Packages {
		for plat, p := range plats {
			sort.Strings(p.Optional)
			p.System = system[major][plat]
			m.Packages[major][plat] = p
		}
	}
	for major, plats := range system {
		for plat := range plats {
			if _, ok := m.Packages[major][plat]; !ok {
				return fmt.Errorf("%s names system packages for %s %s, which has no package file", *in, major, plat)
			}
		}
	}
	data, err := m.Marshal()
	if err != nil {
		return err
	}
	return writeNew(*out, data)
}

// manifestVerify checks a manifest the way a program that reads it does: the format and every member, then the signed sums: they list the manifest under the name of its
// version with the hash of these bytes, and list every package file it names.
func manifestVerify(args []string, stdout io.Writer) error {
	fs := flags("manifest-verify")
	mp := fs.String("manifest", "", "the manifest file")
	sp := fs.String("sums", "", "the sums file (its signed note is verified by release verify)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *mp == "" || *sp == "" || fs.NArg() != 0 {
		return errors.New("manifest-verify needs --manifest and --sums")
	}
	data, err := os.ReadFile(*mp)
	if err != nil {
		return err
	}
	m, err := upgrade.ParseManifest(data)
	if err != nil {
		return err
	}
	text, err := os.ReadFile(*sp)
	if err != nil {
		return err
	}
	entries, err := release.ParseSums(text)
	if err != nil {
		return err
	}
	if release.IsImageDigests(entries) {
		return errors.New("these sums are a signed list of registry digests of images, not the checksums of a release")
	}
	if filepath.Base(*mp) != upgrade.ManifestName(m.Version) {
		return fmt.Errorf("the file is named %s, the version in it makes the name %s", filepath.Base(*mp), upgrade.ManifestName(m.Version))
	}
	if err := upgrade.CheckAgainstSums(m, data, entries); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "manifest OK: %s, version %s, from %s, schema %d, preload changes: %v\n", upgrade.ManifestName(m.Version), m.Version, m.MinFrom, m.SysdbVersion, m.PreloadChanges)
	return err
}

var preloadConstRE = regexp.MustCompile(`(?m)^const PreloadLibraries = "([^"\n]*)"`)

// preloadList reads the fixed preload list of a release from the source file of the instance manager (control-plane/internal/instance/render.go).
func preloadList(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	m := preloadConstRE.FindSubmatch(b)
	if m == nil {
		return nil, fmt.Errorf("%s has no line 'const PreloadLibraries = \"...\"'", path)
	}
	var out []string
	for _, l := range strings.Split(string(m[1]), ",") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out, nil
}

// preloadDirection is the rule of extregistry.PreloadDirection of the control plane (the original, with its tests): add when a library is added and none removed, remove
// when one is removed and none added, none when the sets are equal, mixed when both happen. The order of the list is also part of what a restart changes, so a list that
// has the same libraries in another order is "reordered".
func preloadDirection(old, cur []string) string {
	o, n := map[string]bool{}, map[string]bool{}
	for _, l := range old {
		o[l] = true
	}
	for _, l := range cur {
		n[l] = true
	}
	added, removed := false, false
	for l := range n {
		if !o[l] {
			added = true
		}
	}
	for l := range o {
		if !n[l] {
			removed = true
		}
	}
	switch {
	case added && removed:
		return "mixed"
	case added:
		return "add"
	case removed:
		return "remove"
	case strings.Join(old, ",") != strings.Join(cur, ","):
		return "reordered"
	}
	return "none"
}

// preloadCheck compares the preload list of the previous release with this one and fails when the manifest does not say what the lists say. The flag is not believed on
// the word of whoever wrote the manifest (design section 5).
func preloadCheck(args []string, stdout io.Writer) error {
	fs := flags("preload-check")
	mp := fs.String("manifest", "", "the manifest file")
	oldp := fs.String("old", "", "render.go of the previous release")
	newp := fs.String("new", "", "render.go of this release")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *mp == "" || *oldp == "" || *newp == "" || fs.NArg() != 0 {
		return errors.New("preload-check needs --manifest, --old and --new")
	}
	data, err := os.ReadFile(*mp)
	if err != nil {
		return err
	}
	m, err := upgrade.ParseManifest(data)
	if err != nil {
		return err
	}
	old, err := preloadList(*oldp)
	if err != nil {
		return err
	}
	cur, err := preloadList(*newp)
	if err != nil {
		return err
	}
	dir := preloadDirection(old, cur)
	changes := dir != "none"
	if changes != m.PreloadChanges {
		return fmt.Errorf("the manifest says preload_changes=%v, the lists say %s (%s -> %s)", m.PreloadChanges, dir, strings.Join(old, ","), strings.Join(cur, ","))
	}
	_, err = fmt.Fprintf(stdout, "preload list: %s (%s -> %s); manifest agrees\n", dir, strings.Join(old, ","), strings.Join(cur, ","))
	return err
}

// keysCheck reads the source directory of the shipped keys with the code of the helper and checks what a release needs of it: no stray file, at least one key that is
// not retired, and every key that signs the release is in it and not retired (a server that installs the release then trusts what signed it).
func keysCheck(args []string, stdout io.Writer) error {
	fs := flags("keys-check")
	dir := fs.String("dir", "", "the source directory of the shipped keys")
	var kfs multi
	fs.Var(&kfs, "key-file", "a key file that signs the release (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" || fs.NArg() != 0 {
		return errors.New("keys-check needs --dir")
	}
	keys, strays, err := upgrade.CheckShippedDir(*dir)
	if err != nil {
		return err
	}
	if len(strays) > 0 {
		return fmt.Errorf("%s has files that are not key files: %s (a package ships only <fingerprint>.key and <fingerprint>.retired)", *dir, strings.Join(strays, ", "))
	}
	byFP := map[string]upgrade.KeyInfo{}
	live := 0
	for _, k := range keys {
		byFP[k.Fingerprint] = k
		state := "shipped"
		if k.Retired {
			state = "retired"
		} else if k.KeyString != "" {
			live++
		}
		fmt.Fprintf(stdout, "%s  %s\n", k.Fingerprint, state)
	}
	if live == 0 {
		return fmt.Errorf("%s ships no key that is not retired: no server could verify the next release", *dir)
	}
	for _, kf := range kfs {
		priv, err := readKey(kf)
		if err != nil {
			return err
		}
		fp := fpOf(priv)
		k, ok := byFP[fp]
		switch {
		case !ok || k.KeyString == "":
			return fmt.Errorf("the key %s that signs this release is not in %s: a server that installs the release would not trust what signed it", fp, *dir)
		case k.Retired:
			return fmt.Errorf("the key %s that signs this release is retired in %s", fp, *dir)
		}
	}
	return nil
}

// preloadDiff prints how the preload list of this release differs from the previous one: none, add, remove, reordered or mixed. The release script sets the flag of
// the manifest from it and then has preload-check read the manifest back.
func preloadDiff(args []string, stdout io.Writer) error {
	fs := flags("preload-diff")
	oldp := fs.String("old", "", "render.go of the previous release")
	newp := fs.String("new", "", "render.go of this release")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *oldp == "" || *newp == "" || fs.NArg() != 0 {
		return errors.New("preload-diff needs --old and --new")
	}
	old, err := preloadList(*oldp)
	if err != nil {
		return err
	}
	cur, err := preloadList(*newp)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(stdout, preloadDirection(old, cur))
	return err
}

var controlVersionRE = regexp.MustCompile(`(?m)^\s*default_version\s*=\s*'([^']+)'`)

// checkControlFiles compares the default version that the hand written part of the manifest gives for each extension of the project with the default_version of its .control
// file in the tree: a wrong value would be signed with the release. An extension that is not named kingres_* is a third party's and is not looked for; a kingres_* extension
// without a control file in the tree is an error.
func checkControlFiles(contrib string, exts map[string]upgrade.ManifestExtension) error {
	var names []string
	for n := range exts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !strings.HasPrefix(n, "kingres_") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(contrib, n, n+".control"))
		if err != nil {
			return fmt.Errorf("the extension %s of the manifest has no control file in the tree: %v", n, err)
		}
		m := controlVersionRE.FindSubmatch(b)
		if m == nil {
			return fmt.Errorf("%s.control has no default_version", n)
		}
		if got := string(m[1]); got != exts[n].DefaultVersion {
			return fmt.Errorf("the manifest says default_version %s for %s, the control file of the tree says %s", exts[n].DefaultVersion, n, got)
		}
	}
	return nil
}
