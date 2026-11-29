// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"strings"
	"testing"
)

var (
	d1 = strings.Repeat("a", 64)
	d2 = strings.Repeat("b", 64)
)

func bundledFile() File {
	f := good()
	e := &f.Entries[0]
	e.Bundled, e.TestedVersion = true, "1.1"
	e.Files = []BundledFile{{Major: 18, Path: "$extdir/alpha.so", SHA256: d1}, {Major: 18, Path: "$extdir/alpha/alpha.control", SHA256: d2}}
	return f
}

func TestBundleValidation(t *testing.T) {
	if p := Validate(bundledFile()); len(p) != 0 {
		t.Fatalf("a good bundled file is refused: %v", p)
	}
	cases := []struct {
		name   string
		mutate func(f *File)
		want   string
	}{
		{"refused bundled", func(f *File) { f.Entries[2].Bundled = true }, "cannot be bundled"},
		{"no tested version", func(f *File) { f.Entries[0].TestedVersion = "" }, "needs its testedVersion"},
		{"tested version not listed", func(f *File) { f.Entries[0].TestedVersion = "9.9" }, "not one of its versions"},
		{"contrib without bundled", func(f *File) { f.Entries[0].Bundled, f.Entries[0].Contrib = false, true; f.Entries[0].Files = nil }, "contrib marks a bundled entry"},
		{"contrib with files", func(f *File) { f.Entries[0].Contrib = true }, "contrib entry lists no files"},
		{"files without bundled", func(f *File) { f.Entries[0].Bundled = false }, "only a bundled entry lists files"},
		{"url", func(f *File) { f.Entries[0].Files[0].Path = "https://example.test/alpha.so" }, "must start with"},
		{"absolute path", func(f *File) { f.Entries[0].Files[0].Path = "/usr/lib/alpha.so" }, "must start with"},
		{"dotdot", func(f *File) { f.Entries[0].Files[0].Path = "$extdir/../alpha.so" }, "must start with"},
		{"old libdir prefix", func(f *File) { f.Entries[0].Files[0].Path = "$libdir/alpha.so" }, "must start with"},
		{"empty name", func(f *File) { f.Entries[0].Files[0].Path = "$extdir/" }, "must start with"},
		{"short digest", func(f *File) { f.Entries[0].Files[0].SHA256 = "abc" }, "sha256"},
		{"upper-case digest", func(f *File) { f.Entries[0].Files[0].SHA256 = strings.Repeat("A", 64) }, "sha256"},
		{"major not listed", func(f *File) { f.Entries[0].Files[0].Major = 19 }, "does not list"},
		{"no files for a major", func(f *File) {
			f.Entries[0].Versions = append(f.Entries[0].Versions, MajorVersions{Major: 19, Versions: []string{"1.1"}, Default: "1.1"})
		}, "needs files for major 19"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := bundledFile()
			c.mutate(&f)
			p := Validate(f)
			if len(p) == 0 || !strings.Contains(strings.Join(p, "\n"), c.want) {
				t.Fatalf("problems %v do not mention %q", p, c.want)
			}
		})
	}
	// A contrib entry needs no files.
	f := bundledFile()
	f.Entries[0].Files, f.Entries[0].Contrib = nil, true
	if p := Validate(f); len(p) != 0 {
		t.Fatalf("a contrib entry without files is refused: %v", p)
	}
}

func TestCheckFiles(t *testing.T) {
	e := bundledFile().Entries[0]
	lib, ctl := "$extdir/alpha.so", "$extdir/alpha/alpha.control"
	cases := []struct {
		name  string
		found map[string]string
		major int
		want  string
		in    string
	}{
		{"match", map[string]string{lib: d1, ctl: d2}, 18, DigestMatch, ""},
		{"mismatch", map[string]string{lib: d2, ctl: d2}, 18, DigestMismatch, lib},
		{"missing", map[string]string{lib: d1}, 18, DigestMissing, ctl},
		{"missing empty digest", map[string]string{lib: d1, ctl: ""}, 18, DigestMissing, ctl},
		{"missing wins over mismatch", map[string]string{lib: d2}, 18, DigestMissing, ctl},
		{"nothing found", nil, 18, DigestMissing, lib},
		{"no files for this major: fails closed, never passes", map[string]string{}, 19, DigestMissing, "no digests"},
	}
	for _, c := range cases {
		state, detail := e.CheckFiles(c.major, c.found)
		if state != c.want || !strings.Contains(detail, c.in) {
			t.Errorf("%s: %s %q, want %s containing %q", c.name, state, detail, c.want, c.in)
		}
	}
	if state, _ := (Entry{Bundled: true, Contrib: true}).CheckFiles(18, nil); state != DigestNotApplicable {
		t.Error("a contrib entry has nothing to check")
	}
}
