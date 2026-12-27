// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"fmt"
	"io"
	"maps"
)

// renderRestore prints one restore (backup restore show): the fields as every detail view prints them, then what was not restored, one entry to a line, since an entry
// can be a whole sentence with the statement that adds the object.
func renderRestore(w io.Writer, obj map[string]any) {
	var left []any
	rest := maps.Clone(obj)
	if outer, _ := obj["report"].(map[string]any); outer != nil {
		if inner, _ := outer["report"].(map[string]any); inner != nil {
			left, _ = inner["notRestored"].([]any)
			o, i := maps.Clone(outer), maps.Clone(inner)
			delete(i, "notRestored")
			o["report"], rest["report"] = i, o
		}
	}
	renderDetail(w, rest, nil)
	if len(left) > 0 {
		fmt.Fprintln(w, "\nnot restored")
		for _, x := range left {
			fmt.Fprintln(w, "  "+sanitize(fmt.Sprint(x)))
		}
	}
}
