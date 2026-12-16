// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"strings"
	"testing"
)

// A name that the pattern of the contract refuses is a validation problem before anything is looked at or written; the service here has no system database, so a request
// that got past the check would fail in another way.
func TestCreateRepositoryRefusesANameOutsideThePattern(t *testing.T) {
	s := &Service{}
	for _, name := range []string{"", " ", "a b", "-a", ".a", "_a", "a/b", "a\n", "é", strings.Repeat("a", 64)} {
		_, err := s.CreateRepository(context.Background(), CreateRepositoryRequest{Name: name, Kind: "directory", Directory: "/x"}, "alice")
		items, _ := asValidation(err)
		found := false
		for _, it := range items {
			found = found || it.Field == "name"
		}
		if !found {
			t.Errorf("name %q: error %v, want a validation error on name", name, err)
		}
	}
	for _, name := range []string{"a", "A1", "main-2026.06_x", strings.Repeat("a", 63)} {
		if !repositoryNameRE.MatchString(name) {
			t.Errorf("name %q is refused, want accepted", name)
		}
	}
}
