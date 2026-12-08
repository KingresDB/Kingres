// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restartcard_test

import (
	"reflect"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/restartcard"
)

func TestNothingWaitingIsNoCard(t *testing.T) {
	c := restartcard.Build([]restartcard.Item{{ServerID: "s1", Instance: 1, Group: 0, Role: "primary", Pending: []string{"shared_buffers"}}})
	if c.Needed || len(c.Steps) != 0 || len(c.Servers) != 0 {
		t.Fatalf("a restart that waits for another reason is not the archive's card: %+v", c)
	}
	if c := restartcard.Build(nil); c.Needed || c.Steps == nil || c.Staged == nil {
		t.Fatalf("%+v", c)
	}
}

// B-h and K26: standbys first, then the primaries, the map group's last; a primary is downtime for its group; every staged change of the instances is listed.
func TestTheOrderTheDowntimeAndEveryStagedChange(t *testing.T) {
	arch := []string{"archive_mode"}
	c := restartcard.Build([]restartcard.Item{
		{ServerID: "s2", Instance: 1, Group: 0, Role: "primary", ArchivePending: true, Pending: arch},
		{ServerID: "s1", Instance: 1, Group: 1, Role: "primary", ArchivePending: true, Pending: arch},
		{ServerID: "s2", Instance: 101, Group: 1, Role: "standby", ArchivePending: true, Pending: []string{"archive_mode", "shared_preload_libraries"}},
		{ServerID: "s1", Instance: 100, Group: 0, Role: "standby", ArchivePending: true, Pending: arch},
		// another server, nothing waiting for the archive: not restarted by this card
		{ServerID: "s3", Instance: 1, Group: 2, Role: "primary", Pending: []string{"work_mem"}},
		// an instance of a server on the card that waits only for another change: the restart of the server takes it, so it is listed
		{ServerID: "s1", Instance: 2, Group: 3, Role: "primary", Pending: []string{"max_connections"}},
		// an instance with nothing waiting
		{ServerID: "s1", Instance: 3, Group: 4, Role: "primary"},
	})
	if !c.Needed || !reflect.DeepEqual(c.Servers, []string{"s1", "s2"}) {
		t.Fatalf("%+v", c)
	}
	var order []string
	for _, s := range c.Steps {
		order = append(order, s.ServerID+"/"+itoa(s.Instance))
	}
	want := []string{"s1/100", "s2/101", "s1/1", "s1/2", "s2/1"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order %v, want %v", order, want)
	}
	if !reflect.DeepEqual(c.DowntimeGroups, []int32{0, 1, 3}) {
		t.Fatalf("downtime %v", c.DowntimeGroups)
	}
	for _, s := range c.Steps {
		if s.Downtime != (s.Role == "primary") {
			t.Errorf("%+v", s)
		}
	}
	o := c.OtherChanges()
	if len(o) != 2 || o[0].Name != "max_connections" || o[1].Name != "shared_preload_libraries" {
		t.Fatalf("the other staged changes: %+v", o)
	}
	for _, s := range c.Staged {
		if s.ServerID == "s3" {
			t.Fatalf("a change of a server that is not restarted is listed: %+v", s)
		}
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for ; i > 0; i /= 10 {
		s = string(rune('0'+i%10)) + s
	}
	return s
}
