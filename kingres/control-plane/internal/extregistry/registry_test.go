// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"strings"
	"testing"
)

func b(v bool) *bool { return &v }

func good() File {
	return File{Revision: 1, Entries: []Entry{
		{Name: "alpha", Summary: "a", Status: StatusSupported, Classes: []string{"pureTypes"}, Placement: PlacementEverywhere,
			Versions: []MajorVersions{{Major: 18, Versions: []string{"1.0", "1.1"}, Default: "1.1"}}},
		{Name: "beta", Summary: "b", Status: StatusSupported, Classes: []string{"preload"}, Placement: PlacementPerNode, Preload: []string{"beta"}, PreloadRank: 5, NeedsPreload: true,
			Versions: []MajorVersions{{Major: 18, Versions: []string{"2.0"}, Default: "2.0"}}},
		{Name: "gamma", Summary: "g", Status: StatusRefused, Classes: []string{"refused"}, Overlaps: "columnar", Placement: PlacementEverywhere, Reason: "Duplicates the columnar storage", SQLState: "KE002"},
	}}
}

func TestValidateAcceptsAGoodFile(t *testing.T) {
	if p := Validate(good()); len(p) != 0 {
		t.Fatalf("a good file is refused: %v", p)
	}
}

// Each rule of Validate has a file that breaks only that rule, and the problem names the rule.
func TestValidateRules(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *File)
		want   string
	}{
		{"revision", func(f *File) { f.Revision = 0 }, "revision"},
		{"duplicate name", func(f *File) { f.Entries[1].Name = "alpha" }, "listed twice"},
		{"bad name", func(f *File) { f.Entries[0].Name = "Alpha" }, "valid extension name"},
		{"empty summary", func(f *File) { f.Entries[0].Summary = "" }, "summary"},
		{"status", func(f *File) { f.Entries[0].Status = "maybe" }, "status"},
		{"placement", func(f *File) { f.Entries[0].Placement = "nowhere" }, "placement"},
		{"no classes", func(f *File) { f.Entries[0].Classes = nil }, "classes is empty"},
		{"unknown class", func(f *File) { f.Entries[0].Classes = []string{"magic"} }, "class"},
		{"unknown lock", func(f *File) { f.Entries[0].Locks = []string{"nothing"} }, "feature"},
		{"unknown needsFree", func(f *File) { f.Entries[0].NeedsFree = []string{"nothing"} }, "feature"},
		{"trusted entry that locks", func(f *File) { f.Entries[0].TrustedOK = true; f.Entries[0].Locks = []string{"sharding"} }, "trustedOk entry cannot lock"},
		{"conflict without text", func(f *File) { f.Entries[0].Conflicts = []Conflict{{Feature: "sharding"}} }, "conflict"},
		{"requires unknown", func(f *File) { f.Entries[0].Requires = []string{"nope"} }, "requires"},
		{"refused without reason", func(f *File) { f.Entries[2].Reason = "" }, "refused entry needs"},
		{"refused with a non-KE state", func(f *File) { f.Entries[2].SQLState = "42000" }, "refused entry needs"},
		{"refused with versions", func(f *File) {
			f.Entries[2].Versions = []MajorVersions{{Major: 18, Versions: []string{"1"}, Default: "1"}}
		}, "lists no versions"},
		{"supported without versions", func(f *File) { f.Entries[0].Versions = nil }, "no versions"},
		{"local-only without reason", func(f *File) { f.Entries[0].Status = StatusLocalOnly }, "needs a reason"},
		{"major twice", func(f *File) {
			f.Entries[0].Versions = append(f.Entries[0].Versions, MajorVersions{Major: 18, Versions: []string{"1.0"}, Default: "1.0"})
		}, "twice"},
		{"major below 18", func(f *File) { f.Entries[0].Versions[0].Major = 17 }, "below 18"},
		{"default not listed", func(f *File) { f.Entries[0].Versions[0].Default = "9" }, "default"},
		{"version with comma", func(f *File) { f.Entries[0].Versions[0].Versions = []string{"1,0", "1.1"} }, "not valid"},
		{"needsPreload without library", func(f *File) { f.Entries[0].NeedsPreload = true }, "without a library"},
		{"library without rank", func(f *File) { f.Entries[1].PreloadRank = 0 }, "preloadRank"},
		{"library name", func(f *File) { f.Entries[1].Preload = []string{"Bad-Lib"} }, "library name"},
		{"library twice", func(f *File) { f.Entries[0].Preload = []string{"beta"}; f.Entries[0].PreloadRank = 6 }, "already listed"},
		{"same rank", func(f *File) { f.Entries[0].Preload = []string{"alpha"}; f.Entries[0].PreloadRank = 5 }, "same preloadRank"},
		{"refused class with a supported status", func(f *File) { f.Entries[0].Classes = []string{"refused"} }, "go together"},
		{"refused status without the class", func(f *File) { f.Entries[2].Classes = []string{"conflicting"} }, "go together"},
		{"refused with another class too", func(f *File) { f.Entries[2].Classes = []string{"refused", "hooks"} }, "no other"},
		{"refused without overlap", func(f *File) { f.Entries[2].Overlaps = "" }, "names the component it overlaps"},
		{"refused with unknown overlap", func(f *File) { f.Entries[2].Overlaps = "bananas" }, "names the component it overlaps"},
		{"reason without the component", func(f *File) { f.Entries[2].Reason = "No." }, "must name the component"},
		{"overlap on a supported entry", func(f *File) { f.Entries[0].Overlaps = "sharding" }, "only a refused entry names an overlap"},
		{"summary that is not ASCII", func(f *File) { f.Entries[0].Summary = "caf" + string(rune(0xe9)) + "" }, "not printable ASCII"},
		{"reason that is not ASCII", func(f *File) { f.Entries[2].Reason = "Duplicates the columnar storage " + string(rune(0x2014)) + " no" }, "not printable ASCII"},
		{"a control character", func(f *File) { f.Entries[0].Limits = []string{"a	limit"} }, "not printable ASCII"},
		{"alsoRefuses on a supported entry", func(f *File) { f.Entries[0].AlsoRefuses = []string{"alpha_*"} }, "only a refused entry has alsoRefuses"},
		{"alsoRefuses that is not a name", func(f *File) { f.Entries[2].AlsoRefuses = []string{"Gam ma*"} }, "not a name or a prefix"},
		{"alsoRefuses that is only a star", func(f *File) { f.Entries[2].AlsoRefuses = []string{"*"} }, "not a name or a prefix"},
		{"alsoRefuses that would refuse a supported entry", func(f *File) { f.Entries[2].AlsoRefuses = []string{"alp*"} }, "would refuse the supported entry alpha"},
		{"refused preload", func(f *File) { f.Entries[2].Preload = []string{"gamma"}; f.Entries[2].PreloadRank = 9 }, "refused entry cannot name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := good()
			c.mutate(&f)
			p := Validate(f)
			if len(p) == 0 {
				t.Fatal("the file was accepted")
			}
			if !strings.Contains(strings.Join(p, "\n"), c.want) {
				t.Fatalf("problems %v do not mention %q", p, c.want)
			}
		})
	}
}

func TestColour(t *testing.T) {
	cases := []struct {
		e    Entry
		want string
	}{
		{Entry{Status: StatusSupported}, ColourGreen},
		{Entry{Status: StatusSupported, Limits: []string{"x"}}, ColourAmber},
		{Entry{Status: StatusLocalOnly}, ColourAmber},
		{Entry{Status: StatusSupported, Limits: []string{"x"}, Conflicts: []Conflict{{Feature: "sharding", Text: "t"}}}, ColourRed},
		{Entry{Status: StatusRefused}, ColourRed},
		{Entry{Status: StatusLocalOnly, Conflicts: []Conflict{{Feature: "timepart", Text: "t"}}}, ColourRed},
	}
	for i, c := range cases {
		if got := c.e.Colour(); got != c.want {
			t.Errorf("case %d: colour %s, want %s", i, got, c.want)
		}
	}
}

func TestIsVerified(t *testing.T) {
	if !(Entry{}).IsVerified() || !(Entry{Verified: b(true)}).IsVerified() || (Entry{Verified: b(false)}).IsVerified() {
		t.Fatal("verified unless the file says false")
	}
}

func TestRevisionFollowsTheContent(t *testing.T) {
	a, bb := good(), good()
	if Revision(a) != Revision(bb) || len(Revision(a)) != 16 {
		t.Fatal("equal files must have one 16 character revision")
	}
	bb.Entries[0].Limits = []string{"changed"}
	if Revision(a) == Revision(bb) {
		t.Fatal("a changed file must have another revision")
	}
}

func TestLookups(t *testing.T) {
	r, err := New(good())
	if err != nil {
		t.Fatal(err)
	}
	if e, ok := r.Lookup("beta"); !ok || e.Name != "beta" {
		t.Fatal("beta is not found")
	}
	if _, ok := r.Lookup("delta"); ok {
		t.Fatal("an unlisted name was found")
	}
	e, _ := r.Lookup("alpha")
	if !e.HasVersion(18, "1.0") || e.HasVersion(18, "9.9") || e.HasVersion(19, "1.0") {
		t.Fatal("HasVersion answers wrongly")
	}
	if v, ok := e.VersionsFor(18); !ok || v.Default != "1.1" {
		t.Fatal("VersionsFor(18)")
	}
	if _, ok := e.VersionsFor(19); ok {
		t.Fatal("VersionsFor(19) must fail")
	}
	if _, ok := r.PreloadEntry("beta"); !ok {
		t.Fatal("the preload library is not found")
	}
	if got := r.NeedingLibrary("beta"); len(got) != 1 || got[0].Name != "beta" {
		t.Fatalf("NeedingLibrary = %v", got)
	}
	if got := r.NeedingLibrary("alpha"); len(got) != 0 {
		t.Fatalf("NeedingLibrary(alpha) = %v", got)
	}
	if _, err := New(File{}); err == nil {
		t.Fatal("an empty file must be refused by New")
	}
	// Entries returns a copy.
	r.Entries()[0].Name = "changed"
	if e, _ := r.Lookup("alpha"); e.Name != "alpha" {
		t.Fatal("Entries must return a copy")
	}
}

// A name that a refused entry lists (exactly, or by a prefix) is refused with it.
func TestRefusedByMatchesTheNameAndThePrefixes(t *testing.T) {
	f := good()
	f.Entries[2].AlsoRefuses = []string{"gamma_*", "gamma-bgw"}
	r, err := New(f)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"gamma": true, "gamma_bgw": true, "gamma_": true, "gamma-bgw": true, "gamma-bgw2": false, "alpha": false, "gam": false, "beta_gamma_x": false} {
		if _, got := r.RefusedBy(name); got != want {
			t.Errorf("RefusedBy(%q) = %v, want %v", name, got, want)
		}
	}
	if e, _ := r.RefusedBy("gamma_bgw"); e.Name != "gamma" {
		t.Errorf("the refusing entry is %s", e.Name)
	}
}
