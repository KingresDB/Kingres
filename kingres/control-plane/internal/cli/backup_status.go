// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"io"
)

// renderBackupStatus prints the overview of backup: the switch, the state of WAL archiving, whether a run can start now (issue 114: a run asked for while an instance waits
// for the archive restart is refused with 409 backup_archive_waiting, and this says so before it is asked), and the repositories. --json prints the whole answer.
func renderBackupStatus(w io.Writer, m map[string]any) {
	on, _ := m["enabled"].(bool)
	paused, _ := m["paused"].(bool)
	fmt.Fprintf(w, "enabled  %t\n", on)
	fmt.Fprintf(w, "paused   %t\n", paused)
	if !on {
		return
	}
	if a, ok := m["archiving"].(map[string]any); ok {
		fmt.Fprintf(w, "archiving  %s\n", cell(a["state"], ""))
	}
	if r, ok := m["runReadiness"].(map[string]any); ok {
		if ready, _ := r["ready"].(bool); ready {
			fmt.Fprintln(w, "backup run  can start now")
		} else {
			fmt.Fprintf(w, "backup run  cannot start: %s\n", cell(r["reason"], ""))
			if d, _ := r["detail"].(string); d != "" {
				fmt.Fprintf(w, "            %s\n", d)
			}
			insts, _ := r["instances"].([]any)
			var rows [][]string
			for _, it := range insts {
				i, _ := it.(map[string]any)
				rows = append(rows, []string{cell(i["serverId"], ""), cell(i["instanceId"], ""), cell(i["group"], ""), cell(i["role"], ""), cell(i["downtime"], "")})
			}
			if len(rows) > 0 {
				fmt.Fprintln(w, "waiting for the restart:")
				printTable(w, []string{"server", "instance", "group", "role", "downtime"}, rows)
			}
		}
	}
	repos, _ := m["repositories"].([]any)
	var rows [][]string
	for _, it := range repos {
		r, _ := it.(map[string]any)
		rows = append(rows, []string{cell(r["id"], ""), cell(r["name"], ""), cell(r["state"], "")})
	}
	if len(rows) > 0 {
		fmt.Fprintln(w, "repositories:")
		printTable(w, []string{"id", "name", "state"}, rows)
	}
}
