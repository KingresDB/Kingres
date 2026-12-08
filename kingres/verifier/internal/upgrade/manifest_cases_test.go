// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

// The fixtures of the manifest, shared with the control plane (kingres/control-plane/internal/upgradestore, which cannot import this module and so carries the same
// rules): testdata/manifest-cases.json is made here from the good manifest and its mutations, and both parsers must agree with its verdict on every case.
// To write it: KINGRES_UPDATE_GOLDEN=1 go test ./internal/upgrade -run TestManifestCases.

type manifestCase struct {
	Name     string `json:"name"`
	Valid    bool   `json:"valid"`
	Manifest string `json:"manifest"`
}

func buildManifestCases(t *testing.T) []manifestCase {
	t.Helper()
	enc := func(m Manifest) string {
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	good := goodManifest()
	goodText := enc(good)
	cases := []manifestCase{{Name: "good", Valid: true, Manifest: goodText}}
	mutations := map[string]func(*Manifest){
		"version":            func(m *Manifest) { m.Version = "0.3" },
		"min_from not lower": func(m *Manifest) { m.MinFrom = "0.3.0" },
		"min_from above":     func(m *Manifest) { m.MinFrom = "0.4.0" },
		"min_from text":      func(m *Manifest) { m.MinFrom = "latest" },
		"no schema":          func(m *Manifest) { m.SysdbVersion = 0 },
		"internal version":   func(m *Manifest) { m.InternalVersion = "v1" },
		"no packages":        func(m *Manifest) { m.Packages = nil },
		"major pg17":         func(m *Manifest) { m.Packages["pg17"] = m.Packages["pg18"] },
		"deb12 platform with the Ubuntu file": func(m *Manifest) {
			setPlat(m, "pg18", "deb12-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1_amd64.deb"})
		},
		"deb platform with a deb12 file": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1+deb12_amd64.deb"})
		},
		"deb12 platform with a deb13 file": func(m *Manifest) {
			setPlat(m, "pg18", "deb12-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1+deb13_amd64.deb"})
		},
		"deb12 platform with an rpm": func(m *Manifest) {
			setPlat(m, "pg18", "deb12-amd64", ManifestPlatform{Main: "kingres-pg18-0.3.0-1.el9.x86_64.rpm"})
		},
		"platform deb with a leading zero": func(m *Manifest) {
			setPlat(m, "pg18", "deb012-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1+deb12_amd64.deb"})
		},
		"el9 platform with a deb12 file": func(m *Manifest) {
			setPlat(m, "pg18", "el9-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1+deb12_amd64.deb"})
		},
		"deb file with a suffix that is not deb<N>": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1+ubuntu_amd64.deb"})
		},
		"platform without arch": func(m *Manifest) { m.Packages["pg18"]["deb"] = m.Packages["pg18"]["deb-amd64"] },
		"platform other arch":   func(m *Manifest) { m.Packages["pg18"]["deb-arm64"] = m.Packages["pg18"]["deb-amd64"] },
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
		"leading zero in a file": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-01_amd64.deb"})
		},
		"revision 0": func(m *Manifest) {
			setPlat(m, "pg18", "deb-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-0_amd64.deb"})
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
		"eight optional": func(m *Manifest) {
			p := m.Packages["pg18"]["deb-amd64"]
			for _, part := range []string{"plperl", "jit", "dev"} {
				p.Optional = append(p.Optional, "kingres-"+part+"_0.3.0+pg18-1_amd64.deb")
			}
			p.Optional = append(p.Optional, "x1", "x2", "x3", "x4")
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
		"routing twice":           func(m *Manifest) { m.RoutingSettings = []string{"a", "a"} },
		"routing name":            func(m *Manifest) { m.RoutingSettings = []string{"A B"} },
		"conffile key":            func(m *Manifest) { m.ConffileChanges.Removed = []string{"a b"} },
		"renamed to itself":       func(m *Manifest) { m.ConffileChanges.Renamed = map[string]string{"a": "a"} },
		"notes http":              func(m *Manifest) { m.NotesURL = "http://example.org/x" },
		"notes with space":        func(m *Manifest) { m.NotesURL = "https://example.org/a b" },
		"notes empty":             func(m *Manifest) { m.NotesURL = "" },
		"format 2":                func(m *Manifest) { m.Format = 2 },
		"build_commit upper case": func(m *Manifest) { m.BuildCommit = strPtr("ABCDEF1234") },
		"build_commit too short":  func(m *Manifest) { m.BuildCommit = strPtr("abc123") },
		"build_commit text":       func(m *Manifest) { m.BuildCommit = strPtr("main") },
		"build_commit empty":      func(m *Manifest) { m.BuildCommit = strPtr("") },
	}
	var names []string
	for n := range mutations {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		m := goodManifest()
		mutations[n](&m)
		cases = append(cases, manifestCase{Name: n, Valid: false, Manifest: enc(m)})
	}
	withCommit := goodManifest()
	withCommit.BuildCommit = strPtr("0123456789abcdef0123456789abcdef01234567")
	cases = append(cases, manifestCase{Name: "build_commit present", Valid: true, Manifest: enc(withCommit)})
	withDebian := goodManifest()
	setPlat(&withDebian, "pg18", "deb12-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1+deb12_amd64.deb", System: []string{"libssl3"}})
	setPlat(&withDebian, "pg18", "deb13-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg18-1+deb13_amd64.deb", System: []string{"libssl3t64"}})
	setPlat(&withDebian, "pg19", "deb12-amd64", ManifestPlatform{Main: "kingres_0.3.0+pg19-1+deb12_amd64.deb"})
	cases = append(cases, manifestCase{Name: "debian targets listed", Valid: true, Manifest: enc(withDebian)})
	cases = append(cases,
		manifestCase{Name: "unknown member", Manifest: strings.Replace(goodText, `"format": 1,`, `"format": 1, "surprise": true,`, 1)},
		manifestCase{Name: "build_commit null", Manifest: strings.Replace(goodText, `"format": 1,`, `"format": 1, "build_commit": null,`, 1)},
		manifestCase{Name: "two documents", Manifest: goodText + goodText},
		manifestCase{Name: "empty", Manifest: ""},
		manifestCase{Name: "an array", Manifest: "[]"},
		manifestCase{Name: "no format", Manifest: "{}"},
		manifestCase{Name: "format as text", Manifest: `{"format":"1"}`},
	)
	return cases
}

func TestManifestCases(t *testing.T) {
	cases := buildManifestCases(t)
	const path = "testdata/manifest-cases.json"
	want, _ := json.MarshalIndent(cases, "", "  ")
	want = append(want, '\n')
	if os.Getenv("KINGRES_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.ReplaceAll(string(got), "\r\n", "\n") != string(want) {
		t.Fatal("testdata/manifest-cases.json is not what the cases make now: KINGRES_UPDATE_GOLDEN=1 writes it")
	}
	for _, c := range cases {
		_, err := ParseManifest([]byte(c.Manifest))
		if (err == nil) != c.Valid {
			t.Errorf("%s: valid=%v, the parser says %v", c.Name, c.Valid, err)
		}
	}
}
