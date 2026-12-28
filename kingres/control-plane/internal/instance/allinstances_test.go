// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A list that a conclusion is drawn from is complete or an error.
func TestAllIDs(t *testing.T) {
	root := t.TempDir()
	m := &Manager{root: root}
	write := func(path, text string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marker := func(id int) string {
		b, _ := json.Marshal(Marker{Magic: markerMagic, NodeID: id})
		return string(b)
	}
	role := func(group int32) string {
		b, _ := json.Marshal(Role{Group: group, Role: RolePrimary, Origin: OriginOwn})
		return string(b)
	}
	expect := func(why string, want []int, fail bool) {
		t.Helper()
		got, err := m.AllIDs()
		if (err != nil) != fail || !slices.Equal(got, want) {
			t.Fatalf("%s: %v %v", why, got, err)
		}
	}
	expect("nothing", nil, false)
	if err := os.Mkdir(filepath.Join(root, "7"), 0o700); err != nil {
		t.Fatal(err)
	}
	expect("an empty directory", nil, false)
	write("101/"+MarkerName, marker(101)) // the role of a standby directory without a role file names its group
	expect("a standby", []int{101}, false)
	write("1/"+MarkerName, marker(1))
	expect("a group that is not written yet", nil, true)
	write("1/"+RoleFileName, "{")
	expect("a role file that cannot be read", nil, true)
	write("1/"+RoleFileName, role(0))
	expect("both", []int{1, 101}, false)
	write("2/pgdata/PG_VERSION", "19")
	expect("data without our mark", nil, true)
	if err := os.RemoveAll(filepath.Join(root, "2")); err != nil {
		t.Fatal(err)
	}
	write("2/"+MarkerName, "broken")
	expect("a mark that cannot be read", nil, true)

	m.root = root + "\x00" // cannot be opened
	expect("a root that cannot be listed", nil, true)
	m.root = filepath.Join(root, "absent")
	expect("no directory of instances", nil, false)
}
