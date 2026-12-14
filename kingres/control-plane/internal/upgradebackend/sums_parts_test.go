// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradestore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/upgradetest"
)

// LoadRelease reads a release whose checksums are in parts (0.5.0), a release with the single file (up to 0.4.1) and a page that has both (the parts are used), and the signed files
// that Distribute sends are the parts and their notes.
func TestLoadReleaseReadsPartsAndTheSingleFile(t *testing.T) {
	for name, spec := range map[string]upgradetest.Spec{
		"parts":      {Parts: true, Optional: nil},
		"legacy":     {},
		"both":       {Parts: true, LegacyToo: true},
		"with parts": {Parts: true, Optional: []string{"jit"}},
	} {
		r, err := upgradetest.NewRelease(spec)
		if err != nil {
			t.Fatal(err)
		}
		st := &upgradestore.Store{Root: t.TempDir()}
		if err := r.PutInStore(st); err != nil {
			t.Fatal(err)
		}
		key, _ := r.Trusted()
		rel, err := LoadRelease(st, []upgradestore.Key{key}, "0.3.0", 18)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		signed := strings.Join(rel.SignedFiles(), ",")
		switch name {
		case "legacy":
			if signed != "kingres-SHA256SUMS,kingres-SHA256SUMS.note" {
				t.Errorf("%s: %s", name, signed)
			}
		default:
			if signed != "kingres-SHA256SUMS-manifest,kingres-SHA256SUMS-manifest.note,kingres-SHA256SUMS-pg18-deb,kingres-SHA256SUMS-pg18-deb.note" {
				t.Errorf("%s: %s", name, signed)
			}
		}
		set, err := SetFor(rel.Manifest, 18, "deb-amd64", spec.Optional)
		if err != nil {
			t.Fatal(err)
		}
		if err := rel.CheckFiles(st, set); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		other, _ := upgradetest.NewRelease(spec)
		otherKey, _ := other.Trusted()
		if _, err := LoadRelease(st, []upgradestore.Key{otherKey}, "0.3.0", 18); err == nil {
			t.Errorf("%s: a release that another key signed was read", name)
		}
	}
}
