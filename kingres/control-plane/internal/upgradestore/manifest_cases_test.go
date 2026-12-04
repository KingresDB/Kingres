// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import (
	"encoding/json"
	"errors"
	"os"
	"testing"
)

// M4 of the review: this parser and the one of the verifier (kingres/verifier/internal/upgrade/manifest.go) read the same fixtures and give the same verdict on every
// case. The fixtures are made by the verifier's test (TestManifestCases); a change of a rule there changes the file, and this test then shows what to port.
func TestTheManifestParserAgreesWithTheVerifiersOnEveryCase(t *testing.T) {
	b, err := os.ReadFile("../../../verifier/internal/upgrade/testdata/manifest-cases.json")
	if err != nil {
		t.Skipf("the verifier module is not in this checkout: %v", err)
	}
	var cases []struct {
		Name     string `json:"name"`
		Valid    bool   `json:"valid"`
		Manifest string `json:"manifest"`
	}
	if err := json.Unmarshal(b, &cases); err != nil || len(cases) < 30 {
		t.Fatalf("%v %d", err, len(cases))
	}
	for _, c := range cases {
		_, err := ParseManifest([]byte(c.Manifest))
		if (err == nil) != c.Valid {
			t.Errorf("%s: the verifier says valid=%v, this parser says %v", c.Name, c.Valid, err)
		}
	}
	// a format that is not 1 is told apart from a broken manifest, as in the verifier
	for _, c := range cases {
		if c.Name == "format 2" {
			if _, err := ParseManifest([]byte(c.Manifest)); !errors.Is(err, ErrManifestFormat) {
				t.Errorf("format 2: %v", err)
			}
		}
	}
}
