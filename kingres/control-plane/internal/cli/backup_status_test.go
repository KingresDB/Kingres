// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// Issue 114: backup status says whether archiving waits for a restart and whether a run can start, with the instances that wait.
func TestBackupStatusSaysWhetherARunCanStart(t *testing.T) {
	render := func(doc string) string {
		t.Helper()
		var m map[string]any
		if err := json.Unmarshal([]byte(doc), &m); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		renderBackupStatus(&b, m)
		return b.String()
	}
	waiting := render(`{"enabled":true,"paused":false,"repositories":[{"id":1,"name":"main","state":"ready"}],
		"archiving":{"state":"waitingForRestart"},
		"runReadiness":{"ready":false,"reason":"archiveWaitingForRestart","detail":"WAL archiving is waiting for a restart of instance 1","instances":[{"serverId":"s1","instanceId":1,"group":0,"role":"primary","archiveWaiting":true,"downtime":true}]}}`)
	for _, want := range []string{"archiving  waitingForRestart", "backup run  cannot start: archiveWaitingForRestart", "waiting for the restart:", "s1", "primary", "main"} {
		if !strings.Contains(waiting, want) {
			t.Errorf("missing %q in\n%s", want, waiting)
		}
	}
	ready := render(`{"enabled":true,"paused":false,"repositories":[],"archiving":{"state":"active"},"runReadiness":{"ready":true,"instances":[]}}`)
	if !strings.Contains(ready, "backup run  can start now") || strings.Contains(ready, "waiting for the restart") {
		t.Errorf("%s", ready)
	}
	if off := render(`{"enabled":false,"paused":false}`); !strings.Contains(off, "enabled  false") || strings.Contains(off, "backup run") {
		t.Errorf("%s", off)
	}
}
