// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import "os"

// programEnv is the clean environment of a PostgreSQL program. LC_MESSAGES=C
// keeps the texts that the callers match (pg_rewind, pg_controldata) in
// English; LC_ALL, when set in the environment of the server, would override
// it, so for those two programs LC_ALL is set to C instead of being
// forwarded. Other programs keep LC_ALL: initdb takes the locale of the
// cluster from it.
func programEnv(prog, bin string, lookup func(string) (string, bool)) []string {
	path, _ := lookup("PATH")
	env := []string{"PATH=" + bin + string(os.PathListSeparator) + path, "LC_MESSAGES=C"}
	textMatched := prog == "pg_rewind" || prog == "pg_controldata"
	for _, k := range []string{"LANG", "LC_ALL", "HOME", "LD_LIBRARY_PATH"} {
		if textMatched && k == "LC_ALL" {
			continue
		}
		if v, ok := lookup(k); ok {
			env = append(env, k+"="+v)
		}
	}
	if textMatched {
		env = append(env, "LC_ALL=C")
	}
	return env
}
