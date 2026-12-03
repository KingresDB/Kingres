// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package cli

import (
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

// renderExtension prints one entry of the registry (extension show): the fields as every detail view prints them, then the description as wrapped text and the
// conflicts with other extensions of the registry, one line each (contract 0.38.0). The texts come from the registry; control characters are removed as everywhere.
func renderExtension(w io.Writer, obj map[string]any) {
	rest := make(map[string]any, len(obj))
	for k, v := range obj {
		if k != "description" && k != "extensionConflicts" {
			rest[k] = v
		}
	}
	renderDetail(w, rest, nil)
	if d, _ := obj["description"].(string); strings.TrimSpace(d) != "" {
		fmt.Fprintln(w, "\ndescription")
		for _, l := range wrapWords(sanitize(d), 76) {
			fmt.Fprintln(w, "  "+l)
		}
	}
	if list, _ := obj["extensionConflicts"].([]any); len(list) > 0 {
		fmt.Fprintln(w, "\nconflicts with other extensions")
		for _, x := range list {
			c, _ := x.(map[string]any)
			fmt.Fprintf(w, "  conflicts with %s: %s\n", cell(c["name"], ""), cell(c["text"], ""))
		}
	}
}

// wrapWords breaks a text into lines of at most width characters at spaces (a word longer than the width has a line of its own).
func wrapWords(s string, width int) []string {
	var lines []string
	cur := ""
	for _, word := range strings.Fields(s) {
		switch {
		case cur == "":
			cur = word
		case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(word) <= width:
			cur += " " + word
		default:
			lines = append(lines, cur)
			cur = word
		}
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}
