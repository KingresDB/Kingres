// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
)

func goodManifest() Manifest {
	return Manifest{
		Format: ManifestFormat, Version: "0.3.0", MinFrom: "0.2.0", SysdbVersion: 61, InternalVersion: "1",
		Packages: map[string]map[string]ManifestPlatform{
			"pg18": {
				"deb-amd64": {Main: "kingres_0.3.0+pg18-1_amd64.deb", Optional: []string{"kingres-plpython_0.3.0+pg18-1_amd64.deb"}, System: []string{"libssl3"}},
				"el9-amd64": {Main: "kingres-pg18-0.3.0-1.el9.x86_64.rpm"},
			},
			"pg19": {"deb-amd64": {Main: "kingres_0.3.0+pg19-1_amd64.deb"}},
		},
		Extensions:      map[string]ManifestExtension{"kingres_shard": {DefaultVersion: "0.12", UpdatesFrom: "0.9"}, "kingres_ledger": {DefaultVersion: "0.9", UpdatesFrom: "0.7"}},
		RoutingSettings: []string{"kingres.shard_routing", "kingres.pushdown"},
		PreloadChanges:  false,
		ConffileChanges: ManifestConffile{Removed: []string{"oldKey"}, Renamed: map[string]string{"a": "b"}, NewMandatory: nil},
		NotesURL:        "https://github.com/KingresDB/Kingres/releases/tag/kingres-0.3.0-pg18",
	}
}

func TestAManifestRoundTripsAndIsDeterministic(t *testing.T) {
	m := goodManifest()
	b1, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := m.Marshal()
	if string(b1) != string(b2) || !strings.HasSuffix(string(b1), "\n") {
		t.Error("the bytes are not stable")
	}
	got, err := ParseManifest(b1)
	if err != nil {
		t.Fatal(err)
	}
	b3, _ := got.Marshal()
	if string(b1) != string(b3) {
		t.Errorf("a parsed manifest does not marshal to the same bytes:\n%s\n%s", b1, b3)
	}
	if got.Packages["pg18"]["deb-amd64"].Optional[0] != "kingres-plpython_0.3.0+pg18-1_amd64.deb" || got.SysdbVersion != 61 {
		t.Errorf("%+v", got)
	}
}

func TestAManifestOfAnotherFormatIsToldApart(t *testing.T) {
	b, _ := json.Marshal(map[string]any{"format": 2, "anything": 1})
	if _, err := ParseManifest(b); err != ErrManifestFormat {
		t.Errorf("%v", err)
	}
	for _, bad := range []string{``, `[]`, `{}`, `{"format":"1"}`, `not json`} {
		if _, err := ParseManifest([]byte(bad)); err == nil || err == ErrManifestFormat {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func setPlat(m *Manifest, major, plat string, p ManifestPlatform) { m.Packages[major][plat] = p }

func TestAManifestIsStrict(t *testing.T) {
	good, _ := goodManifest().Marshal()
	extra := strings.Replace(string(good), `"format": 1,`, `"format": 1, "surprise": true,`, 1)
	if _, err := ParseManifest([]byte(extra)); err == nil || !strings.Contains(err.Error(), "surprise") {
		t.Errorf("an unknown member: %v", err)
	}
	if _, err := ParseManifest([]byte(string(good) + string(good))); err == nil {
		t.Error("two documents")
	}
	if _, err := ParseManifest(append([]byte(strings.Repeat(" ", MaxManifest)), good...)); err == nil {
		t.Error("an oversized manifest")
	}
	for name, mod := range map[string]func(*Manifest){
		"version":            func(m *Manifest) { m.Version = "0.3" },
		"min_from not lower": func(m *Manifest) { m.MinFrom = "0.3.0" },
		"min_from above":     func(m *Manifest) { m.MinFrom = "0.4.0" },
		"min_from text":      func(m *Manifest) { m.MinFrom = "latest" },
		"no schema":          func(m *Manifest) { m.SysdbVersion = 0 },
		"internal version":   func(m *Manifest) { m.InternalVersion = "v1" },
		"no packages":        func(m *Manifest) { m.Packages = nil },
		"major pg17":         func(m *Manifest) { m.Packages["pg17"] = m.Packages["pg18"] },
		"platform":           func(m *Manifest) { setPlat(m, "pg18", "suse", m.Packages["pg18"]["deb-amd64"]) },
		"file of another major": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg19-1_amd64.deb"})
		},
		"file of another version": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres_0.2.0+pg18-1_amd64.deb"})
		},
		"rpm in the deb list": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres-pg18-0.3.0-1.el9.x86_64.rpm"})
		},
		"rpm of another target": func(m *Manifest) {
			setPlat(m, "pg18", "el9-amd64", ManifestPlatform{Main: "kingres-pg18-0.3.0-1.fc45.x86_64.rpm"})
		},
		"optional as main": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres-plpython_0.3.0+pg18-1_amd64.deb"})
		},
		"main as optional": func(m *Manifest) {
			p := m.Packages["pg18"]["deb-amd64"]
			p.Optional = []string{p.Main}
			setPlat(m, "pg18", "deb-amd64", p)
		},
		"optional twice": func(m *Manifest) {
			p := m.Packages["pg18"]["deb-amd64"]
			p.Optional = append(p.Optional, p.Optional[0])
			setPlat(m, "pg18", "deb-amd64", p)
		},
		"system package": func(m *Manifest) {
			p := m.Packages["pg18"]["deb-amd64"]
			p.System = []string{"Bad Name"}
			setPlat(m, "pg18", "deb-amd64", p)
		},
		"no extensions":  func(m *Manifest) { m.Extensions = nil },
		"extension name": func(m *Manifest) { m.Extensions["Bad"] = ManifestExtension{DefaultVersion: "1", UpdatesFrom: "1"} },
		"extension version": func(m *Manifest) {
			m.Extensions["kingres_shard"] = ManifestExtension{DefaultVersion: "", UpdatesFrom: "1"}
		},
		"routing twice":      func(m *Manifest) { m.RoutingSettings = []string{"a", "a"} },
		"routing name":       func(m *Manifest) { m.RoutingSettings = []string{"A B"} },
		"conffile key":       func(m *Manifest) { m.ConffileChanges.Removed = []string{"a b"} },
		"renamed to itself":  func(m *Manifest) { m.ConffileChanges.Renamed = map[string]string{"a": "a"} },
		"notes http":         func(m *Manifest) { m.NotesURL = "http://example.org/x" },
		"notes with a space": func(m *Manifest) { m.NotesURL = "https://example.org/a b" },
		"notes empty":        func(m *Manifest) { m.NotesURL = "" },
	} {
		m := goodManifest()
		mod(&m)
		if _, err := m.Marshal(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAManifestIsCoveredByTheSignedSums(t *testing.T) {
	m := goodManifest()
	data, _ := m.Marshal()
	entries := []release.Entry{{Hash: sha256.Sum256(data), Name: ManifestName("0.3.0")}}
	for _, plats := range m.Packages {
		for _, p := range plats {
			entries = append(entries, release.Entry{Name: p.Main})
			for _, o := range p.Optional {
				entries = append(entries, release.Entry{Name: o})
			}
		}
	}
	if err := CheckAgainstSums(m, data, entries); err != nil {
		t.Fatal(err)
	}
	if err := CheckAgainstSums(m, append(data, ' '), entries); err == nil {
		t.Error("another file than the one that is listed")
	}
	if err := CheckAgainstSums(m, data, entries[1:]); err == nil {
		t.Error("a manifest that the sums do not list")
	}
	if err := CheckAgainstSums(m, data, entries[:len(entries)-1]); err == nil {
		t.Error("a package that the sums do not list")
	}
	other := m
	other.Version = "0.3.1"
	if err := CheckAgainstSums(other, data, entries); err == nil {
		t.Error("the version of the manifest is not the version of its file name")
	}
}

// build_commit is optional: absent, the bytes of a manifest are the same as before the key existed; present, it is read back and written back.
func TestBuildCommitIsOptional(t *testing.T) {
	m := goodManifest()
	b, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "build_commit") {
		t.Fatal("an absent build_commit was written")
	}
	m.BuildCommit = strPtr("0123456789abcdef")
	b, err = m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseManifest(b)
	if err != nil || back.BuildCommit == nil || *back.BuildCommit != *m.BuildCommit {
		t.Fatalf("%v %v", back.BuildCommit, err)
	}
}

func strPtr(s string) *string { return &s }
