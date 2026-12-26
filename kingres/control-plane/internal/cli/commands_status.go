// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"io"
)

var clusterStatusCols = []Col{{Head: "name", Path: "name"}, {Head: "health", Path: "health"}, {Head: "version", Path: "version"}, {Head: "databases", Path: "databaseCount"},
	{Head: "open alerts", Path: "openAlerts", Fmt: "alerts"}, {Head: "manager leader", Path: "managerLeader.serverId"}, {Head: "map group available", Path: "mapGroupAvailable"},
	{Head: "servers", Path: "servers", Fmt: "counts"}, {Head: "rebalance needed", Path: "rebalance.needed"}, {Head: "rebalance running", Path: "rebalance.running"}, {Head: "updated", Path: "updatedAt"}}

// renderClusterStatus is the table of the overview followed by why the health is not healthy (issue 126).
func renderClusterStatus(w io.Writer, m map[string]any) {
	renderDetail(w, m, clusterStatusCols)
	printSentences(w, "health reasons", m["healthReasons"])
}

// printSentences lists sentences of the server under a title; nothing when there are none.
func printSentences(w io.Writer, title string, v any) {
	list, _ := v.([]any)
	if len(list) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s:\n", title)
	for _, x := range list {
		fmt.Fprintf(w, "  %s\n", cell(x, ""))
	}
}
