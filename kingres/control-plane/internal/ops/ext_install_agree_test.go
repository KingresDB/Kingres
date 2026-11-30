// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The plan and the install agree (the finding of the release check of 0.2.0): a database that cannot take a cluster-wide install (sharding off) is a blocker of
// the plan for every extension, so the plan never says allowed:true for a request that is answered 422.

func TestPlanSaysNoWhereTheInstallIsNotPossible(t *testing.T) {
	c := newExtCluster(t, "a", "b")
	c.cp.extOn = false
	for _, name := range []string{"fx_pure", "fx_files", "fx_preload", "fx_second"} {
		p := plan(t, c, name, "on")
		if p.Allowed || blockerCodes(p.Blockers) != blkUnsupported {
			t.Errorf("%s: allowed %v, blockers %s", name, p.Allowed, blockerCodes(p.Blockers))
			continue
		}
		b := p.Blockers[0]
		if !strings.Contains(b.Reason, "sharding is off") || !strings.Contains(b.Remedy, "sharding") || b.Count != 0 {
			t.Errorf("%s: %+v", name, b)
		}
		failed := false
		for _, ck := range p.Checks {
			if ck.Name == "sharding" && ck.State == "failed" {
				failed = true
			}
		}
		if !failed {
			t.Errorf("%s: the check sharding did not fail: %+v", name, p.Checks)
		}
		// the request that the plan refuses is answered with the same sentence, as 422 unsupported_operation
		_, err := c.install1(t, name, "")
		pr := wantCode(t, err, problem.UnsupportedOp)
		if !strings.Contains(pr.Detail, "sharding is off") {
			t.Errorf("%s: install detail %q", name, pr.Detail)
		}
	}
	// the removal of an extension that is there
	c.install("fx_pure", "1.0")
	if p := plan(t, c, "fx_pure", "off"); p.Allowed || blockerCodes(p.Blockers) != blkUnsupported {
		t.Errorf("off: allowed %v, blockers %s", p.Allowed, blockerCodes(p.Blockers))
	}
	// the catalogue of the database says the same
	cat, err := c.leader().GetDatabaseExtensionCatalogue(context.Background(), "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range cat.Items {
		if it.Name == "fx_second" && (it.Switch.CanTurnOn || blockerCodes(it.Switch.Blockers) != blkUnsupported) {
			t.Errorf("catalogue fx_second: %+v", it.Switch)
		}
		if it.Name == "fx_pure" && (it.Switch.CanTurnOff || blockerCodes(it.Switch.Blockers) != blkUnsupported) {
			t.Errorf("catalogue fx_pure: %+v", it.Switch)
		}
	}
	// a registry refusal stays the answer for a refused extension: nothing else matters for it
	if p := plan(t, c, "fx_refused", "on"); blockerCodes(p.Blockers) != blkRefused {
		t.Errorf("refused: %s", blockerCodes(p.Blockers))
	}
}

// For every extension and both states: the plan allows the switch exactly when the request is accepted (here the database has sharding on or off).
func TestPlanAndRequestAgreeWhetherShardingIsOnOrOff(t *testing.T) {
	for _, on := range []bool{true, false} {
		c := newExtCluster(t, "a", "b")
		c.cp.extOn = on
		c.install("fx_second", "1.0")
		for _, name := range []string{"fx_pure", "fx_files", "fx_free", "fx_req", "fx_preload"} {
			p := plan(t, c, name, "on")
			_, err := c.install1(t, name, "")
			if p.Allowed != (err == nil) {
				t.Errorf("sharding %v, %s on: plan allowed %v, request error %v", on, name, p.Allowed, err)
			}
		}
		p := plan(t, c, "fx_second", "off")
		_, err := c.leader().PrepareRemoveExtension(context.Background(), "admin", "shop", "fx_second")
		if p.Allowed != (err == nil) {
			t.Errorf("sharding %v, fx_second off: plan allowed %v, request error %v", on, p.Allowed, err)
		}
	}
}

type failingAvailable struct{ *fakeExtSide }

func (failingAvailable) Available(context.Context, string) (bool, error) {
	return false, errors.New("the database cannot be reached")
}

func TestPlanDoesNotAllowWhatCouldNotBeChecked(t *testing.T) {
	c := newExtCluster(t, "a")
	c.leader().clusterExtOverride = failingAvailable{c.ext}
	p := plan(t, c, "fx_pure", "on")
	if p.Allowed || blockerCodes(p.Blockers) != blkNotChecked {
		t.Errorf("allowed %v, blockers %s", p.Allowed, blockerCodes(p.Blockers))
	}
}

// A library that is not preloaded: the remedy names the settings that the extension needs and the second restart.
func TestLibraryRemedyNamesTheSettingsAndTheOrder(t *testing.T) {
	c := newExtCluster(t, "a")
	for _, s := range c.cp.states {
		s.Preload = []string{"kingres_shard", "kingres_ledger", "kingres_columnar", "pg_stat_statements"}
	}
	p := plan(t, c, "fx_preload", "on")
	if p.Allowed || blockerCodes(p.Blockers) != blkLibrary {
		t.Fatalf("no library: %s", blockerCodes(p.Blockers))
	}
	r := p.Blockers[0].Remedy
	for _, want := range []string{"Preload page", "fxlib.mode", "Configuration page", "restart"} {
		if !strings.Contains(r, want) {
			t.Errorf("the remedy of the missing library does not say %q: %q", want, r)
		}
	}
	if got := libraryRemedy(extregistry.Entry{}); got != "Add it on the Preload page and restart the servers." {
		t.Errorf("remedy %q", got)
	}
}

func TestSettingBlockerRemedyIsTheRealProcedure(t *testing.T) {
	c := newExtCluster(t, "a")
	c.cp.states["a"].Settings["fxlib.mode"] = "off"
	p := plan(t, c, "fx_preload", "on")
	if p.Allowed || blockerCodes(p.Blockers) != blkRequirement {
		t.Fatalf("%s", blockerCodes(p.Blockers))
	}
	r := p.Blockers[0].Remedy
	if !strings.Contains(r, "Configuration page") || !strings.Contains(r, "cluster level") || !strings.Contains(r, "restart") {
		t.Errorf("remedy %q", r)
	}
}
