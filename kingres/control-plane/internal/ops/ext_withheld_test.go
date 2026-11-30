// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

// pg_cron is withheld from release 0.2.0 (a refused entry with no overlap). Its plan answers the refusal and nothing else: never a library or a setting remedy
// (settingRemedy and libraryRemedy tell the operator to set the settings on the Configuration page, which is false for pg_cron), and the escape hatch does not let it
// through. This runs on the embedded registry of the release, not on a fixture.
func TestThePlanOfAWithheldExtensionAnswersOnlyTheRefusal(t *testing.T) {
	for _, hatch := range []bool{false, true} {
		for _, state := range []string{"on", "off"} {
			c := newExtCluster(t, "a")
			o := c.leader()
			o.ExtRegistry = extregistry.Default()
			o.ExtAllowUnlisted = hatch
			p := plan(t, c, "pg_cron", state)
			if state == "off" {
				// switching off an extension that is not installed is the plain "nothing to do"; it never talks of settings or libraries
				for _, b := range p.Blockers {
					if b.Code == blkLibrary || b.Code == blkRequirement {
						t.Errorf("hatch %v off: %+v", hatch, b)
					}
				}
				continue
			}
			if p.Allowed || len(p.Blockers) != 1 || p.Blockers[0].Code != blkRefused {
				t.Fatalf("hatch %v: allowed %v, blockers %s", hatch, p.Allowed, blockerCodes(p.Blockers))
			}
			b := p.Blockers[0]
			if b.SQLState == nil || *b.SQLState != "KE002" || !strings.Contains(b.Reason, "Not part of 0.2.0: it cannot be switched on through the control plane yet; planned for a later release") {
				t.Errorf("the refusal must carry KE002 and the reason of the registry: %+v", b)
			}
			for _, bad := range []string{"Configuration page", "Preload page", "restart", "duplicates a function"} {
				if strings.Contains(b.Remedy, bad) || strings.Contains(b.Reason, bad) {
					t.Errorf("the remedy of a withheld extension must not say %q: %q / %q", bad, b.Reason, b.Remedy)
				}
			}
			if !strings.Contains(b.Remedy, "not part of it") {
				t.Errorf("the remedy says that it is not part of this release: %q", b.Remedy)
			}
		}
	}
	// the catalogue shows the entry, red, with the reason, not switchable, and no overlap
	c := newExtCluster(t, "a")
	c.leader().ExtRegistry = extregistry.Default()
	e, err := c.leader().ExtensionCatalogEntry("pg_cron")
	if err != nil {
		t.Fatal(err)
	}
	if e.Status != "refused" || e.Compatibility.Colour != "red" || e.Overlaps != nil || e.Bundled || len(e.PreloadLibraries) != 0 || e.Reason == nil || !strings.Contains(*e.Reason, "planned for a later release") {
		t.Errorf("the catalogue entry of pg_cron: %+v", e)
	}
}
