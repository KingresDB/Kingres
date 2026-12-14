// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package upgradetest holds the fixtures of the cluster tests of the upgrade (phase 19, design cluster-upgrade-phase19-cluster-tests.md): a synthetic release that is signed with
// a key made for the run (never the project release key), and the helper of the upgrade as a test binary with a stand-in package manager. Nothing here is used by kingresd.
package upgradetest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
)

// Spec says what the synthetic release changes. The zero value is a release 0.3.0 for PostgreSQL 18 on Debian that changes an extension version and the schema of the system
// database and nothing else that a rolling upgrade refuses; each field makes it change one more thing that the design lists (section 14).
type Spec struct {
	Version string // default 0.3.0
	Major   int    // default 18
	// Platforms are the manifest platform keys (default deb-amd64). Each gets a main package and the parts of Optional.
	Platforms []string
	Optional  []string // parts: plpython, plperl, jit, dev
	MinFrom   string   // default 0.2.0
	// SysdbVersion is the schema version of the release (default 61).
	SysdbVersion int
	// InternalVersion is the internal API version (default "1"); another value is the release that a rolling upgrade refuses.
	InternalVersion string
	// PreloadChanges makes the manifest say that the preload list changes (a refusal).
	PreloadChanges bool
	// RemovedConfKeys, NewMandatoryKeys are the changes of kingresd.json (a refusal in P14 when a server has or lacks them).
	RemovedConfKeys, NewMandatoryKeys []string
	// RoutingSettings is the list of the settings that the run switches off (default: the five of kingres_shard).
	RoutingSettings []string
	// Extensions maps an extension to its default version (default: kingres_shard 0.11 from 0.10).
	Extensions map[string]string
	// Parts signs the checksums as a release of 0.5.0 does: kingres-SHA256SUMS-pgNN-deb, -pgNN-rpm and -manifest, each with its own note, and no single kingres-SHA256SUMS. LegacyToo
	// adds the single legacy file of the major as release.sh writes it (the manifest and the main packages only; the page of a release of 0.5.0 carries both).
	Parts, LegacyToo bool
	// PackageBytes is the size of each package file (default 4096).
	PackageBytes int
}

func (s Spec) withDefaults() Spec {
	if s.Version == "" {
		s.Version = "0.3.0"
	}
	if s.Major == 0 {
		s.Major = 18
	}
	if len(s.Platforms) == 0 {
		s.Platforms = []string{"deb-amd64"}
	}
	if s.MinFrom == "" {
		s.MinFrom = "0.2.0"
	}
	if s.SysdbVersion == 0 {
		s.SysdbVersion = 61
	}
	if s.InternalVersion == "" {
		s.InternalVersion = "1"
	}
	if s.RoutingSettings == nil {
		s.RoutingSettings = []string{"kingres_shard.enable_routing", "kingres_shard.enable_bulk_routing", "kingres_shard.enable_copy_routing", "kingres_shard.enable_schema_routing",
			"kingres_shard.enable_colocated_insert_select"}
	}
	if s.Extensions == nil {
		s.Extensions = map[string]string{"kingres_shard": "0.11"}
	}
	if s.PackageBytes == 0 {
		s.PackageBytes = 4096
	}
	return s
}

// Release is a synthetic signed release and the key that signed it.
type Release struct {
	Spec Spec
	// Files holds every file of the release by name: the packages, the manifest, the signed sums and their note.
	Files map[string][]byte
	// Set maps each platform to the names of its files (the main package first, then the optional ones).
	Set map[string][]string
	// Key is the public key string (kingres-verify-release+<id>+<key>) and Fingerprint its SHA-256; Private signs more sums (an endorsement, a second signature).
	Key         string
	Fingerprint string
	Private     ed25519.PrivateKey
}

// Names of the signed files.
const (
	SumsName = "kingres-SHA256SUMS"
	NoteName = "kingres-SHA256SUMS.note"
)

func debName(part string, v string, major int, suffix string) string {
	p := "kingres"
	if part != "" {
		p += "-" + part
	}
	return fmt.Sprintf("%s_%s+pg%d-1%s_amd64.deb", p, v, major, suffix)
}

func rpmName(part, v string, major int, dist string) string {
	p := fmt.Sprintf("kingres-pg%d", major)
	if part != "" {
		if part == "dev" {
			part = "devel"
		}
		p += "-" + part
	}
	return fmt.Sprintf("%s-%s-1.%s.x86_64.rpm", p, v, dist)
}

// PackageName is the file name of a package of a platform ("deb-amd64" for Ubuntu, "deb12-amd64" and "deb13-amd64" for the Debian targets of ADR 0076, "el9-amd64",
// "fc45-amd64"); part is "" for the main package.
func PackageName(platform, part, version string, major int) string {
	if strings.HasPrefix(platform, "deb") {
		suffix := ""
		if fam := strings.TrimSuffix(platform, "-amd64"); fam != "deb" {
			suffix = "+" + fam // +deb12, +deb13
		}
		return debName(part, version, major, suffix)
	}
	return rpmName(part, version, major, strings.TrimSuffix(platform, "-amd64"))
}

// KeyOf makes a key string and its fingerprint from a key pair, in the form that the project publishes.
func KeyOf(pub ed25519.PublicKey) (keyString, fingerprint string) {
	id := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub...))
	fp := sha256.Sum256(pub)
	return upgradestore.KeyName + "+" + hex.EncodeToString(id[:4]) + "+" + base64.StdEncoding.EncodeToString(append([]byte{1}, pub...)), hex.EncodeToString(fp[:])
}

// SignNote signs the text as the release tool does: the text, an empty line, and one line for each key.
func SignNote(text []byte, keys ...ed25519.PrivateKey) []byte {
	var b bytes.Buffer
	b.Write(text)
	b.WriteString("\n")
	for _, k := range keys {
		pub := k.Public().(ed25519.PublicKey)
		id := sha256.Sum256(append([]byte(upgradestore.KeyName+"\n\x01"), pub...))
		line := append(append([]byte{}, id[:4]...), ed25519.Sign(k, text)...)
		b.WriteString("— " + upgradestore.KeyName + " " + base64.StdEncoding.EncodeToString(line) + "\n")
	}
	return b.Bytes()
}

// NewRelease makes a release for the spec with a new key. Every call makes another key, so a test that trusts one release does not trust another.
func NewRelease(spec Spec) (*Release, error) {
	spec = spec.withDefaults()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	r := &Release{Spec: spec, Files: map[string][]byte{}, Set: map[string][]string{}, Private: priv}
	r.Key, r.Fingerprint = KeyOf(pub)
	packages := map[string]any{}
	var mains []string
	for _, plat := range spec.Platforms {
		var names []string
		main := PackageName(plat, "", spec.Version, spec.Major)
		mains = append(mains, main)
		names = append(names, main)
		var optional []string
		for _, part := range spec.Optional {
			optional = append(optional, PackageName(plat, part, spec.Version, spec.Major))
		}
		sort.Strings(optional)
		names = append(names, optional...)
		for _, n := range names {
			// the content of a package is not a package: the stand-in does not open it, and the hash is what the checks use; it differs by name and by release
			body := make([]byte, spec.PackageBytes)
			copy(body, []byte("synthetic "+spec.Version+" "+n))
			r.Files[n] = body
		}
		entry := map[string]any{"main": main}
		if len(optional) > 0 {
			entry["optional"] = optional
		}
		packages[plat] = entry
		r.Set[plat] = names
	}
	exts := map[string]any{}
	for name, def := range spec.Extensions {
		exts[name] = map[string]any{"default_version": def, "updates_from": "0.1"}
	}
	manifest := map[string]any{
		"format": 1, "version": spec.Version, "min_from": spec.MinFrom,
		"packages":      map[string]any{fmt.Sprintf("pg%d", spec.Major): packages},
		"sysdb_version": spec.SysdbVersion, "internal_version": spec.InternalVersion,
		"extensions": exts, "routing_settings": spec.RoutingSettings, "preload_changes": spec.PreloadChanges,
		"conffile_changes": map[string]any{"removed": nonNil(spec.RemovedConfKeys), "renamed": map[string]string{}, "new_mandatory": nonNil(spec.NewMandatoryKeys)},
		"notes_url":        "https://example.org/kingres/" + spec.Version,
	}
	mb, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, err
	}
	r.Files[upgradestore.ManifestName(spec.Version)] = append(mb, '\n')
	var names []string
	for n := range r.Files {
		names = append(names, n)
	}
	sort.Strings(names)
	line := func(n string) string {
		h := sha256.Sum256(r.Files[n])
		return fmt.Sprintf("%s  %s\n", hex.EncodeToString(h[:]), n)
	}
	if !spec.Parts || spec.LegacyToo {
		var sums bytes.Buffer
		for _, n := range names {
			// the legacy file that release.sh writes for the page of a major lists the manifest and the main packages only (what a node of 0.4.x reads)
			if spec.Parts && n != upgradestore.ManifestName(spec.Version) && !slices.Contains(mains, n) {
				continue
			}
			sums.WriteString(line(n))
		}
		r.Files[SumsName] = sums.Bytes()
		r.Files[NoteName] = SignNote(sums.Bytes(), priv)
	}
	if spec.Parts {
		parts := map[string]*bytes.Buffer{}
		for _, n := range names {
			p := PartName(n, spec.Major)
			if parts[p] == nil {
				parts[p] = &bytes.Buffer{}
			}
			parts[p].WriteString(line(n))
		}
		for p, b := range parts {
			r.Files[p] = b.Bytes()
			r.Files[upgradestore.NoteOf(p)] = SignNote(b.Bytes(), priv)
		}
	}
	return r, nil
}

// PartName is the part of the signed checksums that lists a file, as release.sh splits them: kingres-SHA256SUMS-pgNN-deb, -pgNN-rpm, or -manifest.
func PartName(file string, major int) string {
	switch {
	case strings.HasSuffix(file, ".json"):
		return "kingres-SHA256SUMS-manifest"
	case strings.HasSuffix(file, ".rpm"):
		return fmt.Sprintf("kingres-SHA256SUMS-pg%d-rpm", major)
	}
	return fmt.Sprintf("kingres-SHA256SUMS-pg%d-deb", major)
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// Names returns the names of all the files, sorted.
func (r *Release) Names() []string {
	var out []string
	for n := range r.Files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// WriteDir writes every file into dir (a plain directory, for an upload or a fake release server).
func (r *Release) WriteDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for n, b := range r.Files {
		if err := os.WriteFile(filepath.Join(dir, n), b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// PutInStore writes every file into the store as the fetch would have (the sums and their note included).
func (r *Release) PutInStore(st *upgradestore.Store) error {
	for n, b := range r.Files {
		if _, err := st.Put(r.Spec.Version, r.Spec.Major, n, bytes.NewReader(b), int64(len(b))); err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
	}
	return nil
}

// Trusted is the key as the store reads it (what the repository's trusted keys give the checks).
func (r *Release) Trusted() (upgradestore.Key, error) { return upgradestore.ParseKeyString(r.Key) }

// KeyFile writes the key string into a file (the stub of the helper reads it as a shipped key) and returns the path.
func (r *Release) KeyFile(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "release.key")
	return p, os.WriteFile(p, []byte(r.Key+"\n"), 0o600)
}

// NewKey makes a key that no release is signed with: the key string, its fingerprint and the private key.
func NewKey() (keyString, fingerprint string, priv ed25519.PrivateKey, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", "", nil, err
	}
	keyString, fingerprint = KeyOf(pub)
	return keyString, fingerprint, priv, nil
}

// StatementWithTool makes a statement of the project about a key with kingres-release-tool (the real tool, as an operator would): "endorse" with the key string of the key to
// endorse, or "retire" with its fingerprint. signer is the private key of a key that the servers trust (the key of the run); days is how long the statement is valid.
func StatementWithTool(tool, kind string, signer ed25519.PrivateKey, subject string, days int) ([]byte, error) {
	dir, err := os.MkdirTemp(os.Getenv("KINGRES_TEST_ROOT"), "stmt")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	kf := filepath.Join(dir, "signer.key")
	if err := os.WriteFile(kf, []byte(base64.StdEncoding.EncodeToString(signer.Seed())+"\n"), 0o600); err != nil {
		return nil, err
	}
	out := filepath.Join(dir, "statement")
	args := []string{kind, "--key-file", kf, "--days", fmt.Sprint(days), "--out", out}
	switch kind {
	case "endorse":
		args = append(args, "--key-string", subject)
	case "retire":
		args = append(args, "--fingerprint", subject)
	default:
		return nil, fmt.Errorf("the statement %q is not one that the tool makes", kind)
	}
	if b, err := exec.Command(tool, args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("%s %s: %v: %s", tool, kind, err, b)
	}
	return os.ReadFile(out)
}
