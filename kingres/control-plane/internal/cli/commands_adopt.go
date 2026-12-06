// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"io"
)

// The commands of the adoption of an existing database (issue 59, ADR 0070; contract 0.91.0, a placeholder revision).

func init() {
	specs = append(specs,
		Spec{Name: "database unmanaged", Short: "databases that SQL made and the control plane does not manage, and whether each can be adopted", Op: "listUnmanagedDatabases",
			Cols: []Col{{Head: "name", Path: "name"}, {Head: "owner", Path: "owner"}, {Head: "encoding", Path: "encoding"}, {Head: "size", Path: "sizeBytes", Fmt: "bytes"},
				{Head: "adoptable", Path: "adoptable"}, {Head: "refusals", Path: "refusalCount"}}},
		Spec{Name: "database adopt-check", Short: "the preflight of an adoption: what refuses, what must be acknowledged, what was found (exit status 7 when the database cannot be adopted)", Op: "getDatabaseAdoption",
			Args: []ArgSpec{dbArg}, Detail: renderAdoption, Verdict: adoptionVerdict},
		Spec{Name: "database adopt", Short: "adopt a database that SQL made into the control plane (no data is moved and no database is created on any server)", Op: "adoptDatabase", Async: true,
			Long: "Registers an existing database so that the settings, the approximate aggregates and the table ledger work on it. Run 'database adopt-check' first.\n" +
				"--confirm must be the name of the database again. Every warning of the check must be acknowledged with --ack CODE (repeat the flag, or comma separated).\n" +
				"--ledger-mode optIn installs the ledger extension (a database that already has it needs optIn); --owner and --durability change what the request names.\n" +
				"There is no way back in 0.4.0: the registration is removed only by dropping the database through the control plane.",
			Args: []ArgSpec{dbArg},
			Flags: []FlagSpec{{Name: "confirm", Body: "confirm", Kind: "string", Help: "the name of the database, typed again", Required: true},
				bf("owner", "general.owner", "string", "the new owner role (it must exist on every server)"), bf("ledger-mode", "ledger.mode", "string", "off or optIn"),
				bf("ledger-digest-seconds", "ledger.digestIntervalSeconds", "int", "seconds between ledger digests"), bf("durability", "replication.durability", "string", "async, sync or syncApply"),
				bf("ack", "acknowledge", "list", "the code of a warning that you accept (repeat, or comma separated)")}},
	)
}

// adoptionVerdict makes the command fail with the conflict code when the database cannot be adopted, so that a script can branch on it.
func adoptionVerdict(obj map[string]any) error {
	if ok, has := obj["adoptable"].(bool); has && !ok {
		return exitf(ExitConflict, "the database cannot be adopted")
	}
	return nil
}

// renderAdoption prints a preflight: the verdict, then the checks (the refusals first, as the server orders them), then what was found.
func renderAdoption(w io.Writer, obj map[string]any) {
	ok, _ := obj["adoptable"].(bool)
	if ok {
		fmt.Fprintln(w, "adoptable: yes")
	} else {
		fmt.Fprintln(w, "adoptable: NO")
	}
	if cs, _ := obj["checks"].([]any); len(cs) > 0 {
		fmt.Fprintln(w)
		renderList(w, cs, []Col{{Head: "severity", Path: "severity"}, {Head: "code", Path: "code"}, {Head: "object", Path: "object"}, {Head: "servers", Path: "servers"}, {Head: "message", Path: "message"}})
	}
	if d, _ := obj["detected"].(map[string]any); d != nil {
		fmt.Fprintln(w)
		renderDetail(w, d, []Col{{Head: "owner", Path: "owner"}, {Head: "encoding", Path: "encoding"}, {Head: "lc_collate", Path: "lcCollate"}, {Head: "lc_ctype", Path: "lcCtype"},
			{Head: "locale provider", Path: "localeProvider"}, {Head: "durability", Path: "durability"}, {Head: "ledger", Path: "ledger.present"}, {Head: "ledger version", Path: "ledger.version"},
			{Head: "extensions", Path: "extensions"}, {Head: "exists on", Path: "existsOn"}, {Head: "missing on", Path: "missingOn"}})
	}
}
