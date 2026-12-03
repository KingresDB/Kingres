// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"strings"
	"testing"
)

// described is the good file of the other tests with a description on every entry and one mutual conflict (alpha and gamma).
func described() File {
	f := good()
	for i := range f.Entries {
		f.Entries[i].Description = "A short paragraph about " + f.Entries[i].Name + "."
	}
	f.Entries[0].ExtensionConflicts = []ExtensionConflict{{Name: "gamma", Text: "Both do the same thing."}}
	f.Entries[2].ExtensionConflicts = []ExtensionConflict{{Name: "alpha", Text: "Both do the same thing."}}
	return f
}

func TestDescribedFileIsAccepted(t *testing.T) {
	f := described()
	if p := Validate(f); len(p) != 0 {
		t.Fatalf("Validate: %v", p)
	}
	if p := ValidateDescriptions(f); len(p) != 0 {
		t.Fatalf("ValidateDescriptions: %v", p)
	}
}

// A file without descriptions is valid for the lookups (a fixture of a test need not carry one) but never for the generator.
func TestAMissingDescriptionIsFound(t *testing.T) {
	f := good()
	if p := ValidateDescriptions(f); len(p) != len(f.Entries) {
		t.Fatalf("every entry without a description is a problem, got %v", p)
	}
	// Each of the three statuses needs one.
	f = described()
	f.Entries[1].Status = StatusLocalOnly
	f.Entries[1].Reason = "local tables only"
	f.Entries[1].Description = "  "
	p := ValidateDescriptions(f)
	if len(p) != 1 || !strings.Contains(p[0], "beta") || !strings.Contains(p[0], "description is empty") {
		t.Fatalf("a blank description of a local-only entry: %v", p)
	}
}

func TestDescriptionRules(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"line break":   {"one\ntwo", "line breaks"},
		"not ASCII":    {"café", "printable ASCII"},
		"too long":     {strings.Repeat("a", MaxDescription+1), "at most"},
		"double blank": {"a  b", "doubled spaces"},
		"end blank":    {"a ", "doubled spaces or spaces at the ends"},
	}
	for name, c := range cases {
		f := described()
		f.Entries[0].Description = c.text
		p := ValidateDescriptions(f)
		if len(p) != 1 || !strings.Contains(p[0], c.want) {
			t.Errorf("%s: %v", name, p)
		}
	}
	f := described()
	f.Entries[0].Description = strings.Repeat("a", MaxDescription)
	if p := ValidateDescriptions(f); len(p) != 0 {
		t.Errorf("a description of exactly the longest size is refused: %v", p)
	}
}

func TestExtensionConflictRules(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *File)
		want   string
	}{
		{"itself", func(f *File) { f.Entries[0].ExtensionConflicts = []ExtensionConflict{{Name: "alpha", Text: "x"}} }, "itself"},
		{"unknown name", func(f *File) { f.Entries[1].ExtensionConflicts = []ExtensionConflict{{Name: "nope", Text: "x"}} }, "not an entry"},
		{"twice", func(f *File) {
			f.Entries[0].ExtensionConflicts = append(f.Entries[0].ExtensionConflicts, ExtensionConflict{Name: "gamma", Text: "again"})
		}, "twice"},
		{"no text", func(f *File) { f.Entries[0].ExtensionConflicts[0].Text = " " }, "no text"},
		{"not ASCII", func(f *File) { f.Entries[0].ExtensionConflicts[0].Text = "café" }, "printable ASCII"},
		{"not mutual", func(f *File) { f.Entries[2].ExtensionConflicts = nil }, "does not list it back"},
	}
	for _, c := range cases {
		f := described()
		c.mutate(&f)
		p := Validate(f)
		if len(p) == 0 || !strings.Contains(strings.Join(p, "\n"), c.want) {
			t.Errorf("%s: want a problem with %q, got %v", c.name, c.want, p)
		}
	}
}

// The registry that ships has a description on every entry, and its conflicts are documented lines between entries of the registry.
func TestEmbeddedEntriesAreDescribed(t *testing.T) {
	f := generated
	if p := ValidateDescriptions(f); len(p) != 0 {
		t.Fatalf("the embedded registry: %v", p)
	}
	for _, e := range f.Entries {
		if len(e.Description) < 80 {
			t.Errorf("%s: a description of %d characters says too little", e.Name, len(e.Description))
		}
		if e.Status == StatusRefused && !strings.Contains(e.Description, "refuses it") {
			t.Errorf("%s: a refused entry says in its description that it is refused", e.Name)
		}
		if e.Status != StatusRefused && !strings.Contains(e.Description, "sharding on in the database") {
			t.Errorf("%s: a description says that the extension needs sharding on in the database", e.Name)
		}
		if e.Status != StatusRefused && e.TrustedOK && !strings.Contains(e.Description, "trusted") {
			t.Errorf("%s: a trusted entry says so in its description", e.Name)
		}
		if !e.TrustedOK && e.Status != StatusRefused && !strings.Contains(e.Description, "superuser") {
			t.Errorf("%s: an entry that is not trusted says in its description that it needs a superuser", e.Name)
		}
		if len(e.Preload) > 0 && !strings.Contains(e.Description, "preload list") {
			t.Errorf("%s: an entry with a preload library says so in its description", e.Name)
		}
		for _, s := range e.Settings {
			if !strings.Contains(e.Description, s.Name) {
				t.Errorf("%s: the description names the required setting %s", e.Name, s.Name)
			}
		}
		for _, r := range e.Requires {
			if !strings.Contains(e.Description, r) {
				t.Errorf("%s: the description names the extension it requires, %s", e.Name, r)
			}
		}
	}
}
