// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package extregistry

import (
	"fmt"
	"strings"
)

// MaxDescription is the longest description of an entry, in characters.
const MaxDescription = 1500

// ExtensionConflict is a line of the conflicts between extensions of the registry (design, "Descriptions and conflicts between extensions"): another entry that
// this one conflicts or overlaps with, and how. It is information for the console and the command line; no operation is refused because of it.
type ExtensionConflict struct {
	Name string `yaml:"name" json:"name"`
	Text string `yaml:"text" json:"text"`
}

// validConflictsBetween checks the lines of extensionConflicts: they name another entry of the file, once, with a text and printable ASCII, and the relation is mutual
// (when A lists B, B lists A). It is part of Validate, so a file that is read by any test is checked.
func validConflictsBetween(f File, add func(string, ...any)) {
	byName := map[string]Entry{}
	for _, e := range f.Entries {
		byName[e.Name] = e
	}
	for i, e := range f.Entries {
		w := fmt.Sprintf("entry %d (%q)", i, e.Name)
		seen := map[string]bool{}
		for j, c := range e.ExtensionConflicts {
			switch {
			case c.Name == e.Name:
				add("%s: extensionConflicts[%d] names the entry itself", w, j)
				continue
			case seen[c.Name]:
				add("%s: extensionConflicts[%d] names %q twice", w, j, c.Name)
				continue
			}
			seen[c.Name] = true
			other, ok := byName[c.Name]
			if !ok {
				add("%s: extensionConflicts[%d] names %q, which is not an entry", w, j, c.Name)
				continue
			}
			if strings.TrimSpace(c.Text) == "" {
				add("%s: extensionConflicts[%d] (%s) has no text", w, j, c.Name)
			} else if !printable(c.Text) {
				add("%s: extensionConflicts[%d].text has a character that is not printable ASCII", w, j)
			}
			back := false
			for _, o := range other.ExtensionConflicts {
				if o.Name == e.Name {
					back = true
				}
			}
			if !back {
				add("%s: extensionConflicts lists %q, but %q does not list it back (a conflict is mutual)", w, c.Name, c.Name)
			}
		}
	}
}

// ValidateDescriptions checks that every entry has a description of the shape of the design: not empty (the registry has no entry without one), printable ASCII, one
// paragraph, at most MaxDescription characters. The generator applies it to the file it reads, so that an entry cannot ship without a description; Validate does not,
// so that a hand-made file of a test need not carry one.
func ValidateDescriptions(f File) []string {
	var p []string
	for i, e := range f.Entries {
		w := fmt.Sprintf("entry %d (%q)", i, e.Name)
		d := e.Description
		switch {
		case strings.TrimSpace(d) == "":
			p = append(p, fmt.Sprintf("%s: description is empty (every supported, local-only and refused entry needs one)", w))
		case strings.ContainsAny(d, "\r\n"):
			p = append(p, fmt.Sprintf("%s: description must be one paragraph without line breaks", w))
		case !printable(d):
			p = append(p, fmt.Sprintf("%s: description has a character that is not printable ASCII", w))
		case len(d) > MaxDescription:
			p = append(p, fmt.Sprintf("%s: description has %d characters, at most %d", w, len(d), MaxDescription))
		case strings.TrimSpace(d) != d || strings.Contains(d, "  "):
			p = append(p, fmt.Sprintf("%s: description must not have doubled spaces or spaces at the ends", w))
		}
	}
	return p
}
