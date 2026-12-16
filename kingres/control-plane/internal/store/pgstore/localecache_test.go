// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgstore

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The page of the options of a database probes each locale name once for a run of the instance, not once for every request.
func TestTheLocaleProbeRunsOncePerNameAndRunOfTheInstance(t *testing.T) {
	in := []api.CollationOption{{Name: "C", IsDefault: true}, {Name: "en_US.utf8"}, {Name: "en_US"}, {Name: "de_DE.utf8"}}
	probes := map[string]int{}
	probe := func(name string) (bool, error) {
		probes[name]++
		return name != "en_US", nil // the alias that the operating system does not have
	}
	var c localeCache
	for i := 0; i < 3; i++ {
		out, err := c.filter("run1", in, probe)
		if err != nil || len(out) != 3 || out[0].Name != "C" || out[1].Name != "en_US.utf8" || out[2].Name != "de_DE.utf8" {
			t.Fatalf("%v %+v", err, out)
		}
	}
	for name, n := range probes {
		if n != 1 {
			t.Errorf("%s was probed %d times", name, n)
		}
	}
	if probes["C"] != 0 {
		t.Error("the default is not probed")
	}
	// a restart of the instance (another key) is probed again
	if _, err := c.filter("run2", in, probe); err != nil || probes["en_US.utf8"] != 2 {
		t.Errorf("a new run: %v %v", err, probes)
	}
	// an error is not remembered
	c = localeCache{}
	failing := true
	flaky := func(string) (bool, error) {
		if failing {
			return false, errors.New("connection lost")
		}
		return true, nil
	}
	if _, err := c.filter("k", in, flaky); err == nil {
		t.Fatal("the error was swallowed")
	}
	failing = false
	if out, err := c.filter("k", in, flaky); err != nil || len(out) != 4 {
		t.Fatalf("after the error: %v %+v", err, out)
	}
}
