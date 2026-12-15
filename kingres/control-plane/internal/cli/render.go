// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Col is one column of a table, or one row of a detail view.
type Col struct {
	// Head is the column heading.
	Head string
	// Path is a dotted path into the JSON object ("progress.percent").
	Path string
	// Fmt is "" (plain), "bytes" (a size), "pct" (a percentage) "alerts" (open alert counts per severity with a partial marker) "count"
	// (the number of elements of a list) or "counts" (an object of counts as "live 3, suspect 1", zeros left out).
	Fmt string
}

// lookup follows a dotted path; a missing member gives nil.
func lookup(v any, path string) any {
	for _, p := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[p]
	}
	return v
}

// cell renders a JSON value for a table: null is "-" (not available, never 0).
func cell(v any, f string) string {
	s, _ := cellCut(v, f)
	return s
}

// cellCut is cell that also says whether it cut the text of a document (a value that is not a scalar or a list of scalars, longer than 70 characters): a text that happens to end
// in "..." is not a cut one.
func cellCut(v any, f string) (string, bool) {
	switch f {
	case "count":
		if l, ok := v.([]any); ok {
			return strconv.Itoa(len(l)), false
		}
		return "-", false
	case "counts":
		if m, ok := v.(map[string]any); ok {
			return countsLine(m), false
		}
	case "alerts":
		if m, ok := v.(map[string]any); ok {
			return alertCounts(m), false
		}
	case "bytes":
		if n, ok := v.(json.Number); ok {
			if i, err := n.Int64(); err == nil {
				return humanBytes(i), false
			}
		}
	case "storage":
		if m, ok := v.(map[string]any); ok {
			return storageText(m), false
		}
	case "pct":
		if n, ok := v.(json.Number); ok {
			if f, err := n.Float64(); err == nil {
				return strconv.FormatFloat(f, 'f', 0, 64) + "%", false
			}
			return n.String() + "%", false
		}
	}
	switch x := v.(type) {
	case nil:
		return "-", false
	case string:
		if x == "" {
			return "-", false
		}
		return strings.Join(strings.Fields(sanitize(strings.ReplaceAll(x, "\n", " "))), " "), false
	case json.Number:
		return x.String(), false
	case bool:
		return strconv.FormatBool(x), false
	case []any:
		if len(x) == 0 {
			return "-", false
		}
		parts := make([]string, len(x))
		scalar := true
		for i, e := range x {
			switch e.(type) {
			case map[string]any, []any:
				scalar = false
			}
			parts[i] = cell(e, "")
		}
		if scalar {
			return strings.Join(parts, ","), false
		}
	}
	b, _ := json.Marshal(v)
	s := string(b)
	if utf8.RuneCountInString(s) > 70 {
		return string([]rune(s)[:67]) + "...", true
	}
	return s, false
}

// storageText names the storage of a table: its access method, or for a partitioned table (the contract gives it no access method of its own) "partitioned" with the number
// of partitions in each format when the answer has them: "partitioned (heap 3, columnar 1)".
func storageText(m map[string]any) string {
	if am, ok := m["accessMethod"].(string); ok && am != "" {
		return sanitize(am)
	}
	var parts []string
	if pf, ok := m["partitionFormats"].(map[string]any); ok {
		for _, k := range []string{"heap", "columnar", "other"} {
			if n, ok := pf[k].(json.Number); ok && n.String() != "0" {
				parts = append(parts, k+" "+n.String())
			}
		}
	}
	if len(parts) == 0 {
		return "partitioned"
	}
	return "partitioned (" + strings.Join(parts, ", ") + ")"
}

// countsLine writes an object of counts as "live 3, suspect 1": the members that
// are not zero, and "live" always, so that nothing of the object is cut off.
func countsLine(m map[string]any) string {
	var parts []string
	keys := sortedKeys(m)
	sort.SliceStable(keys, func(i, j int) bool { return keys[i] == "live" && keys[j] != "live" })
	for _, k := range keys {
		n := cell(m[k], "")
		if n == "0" && k != "live" {
			continue
		}
		parts = append(parts, k+" "+n)
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, ", ")
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// printTable writes rows with aligned columns (two spaces between them).
func printTable(w io.Writer, head []string, rows [][]string) {
	width := make([]int, len(head))
	for i, h := range head {
		width[i] = utf8.RuneCountInString(h)
	}
	for _, r := range rows {
		for i, c := range r {
			if n := utf8.RuneCountInString(c); n > width[i] {
				width[i] = n
			}
		}
	}
	line := func(cells []string) {
		var sb strings.Builder
		for i, c := range cells {
			sb.WriteString(c)
			if i < len(cells)-1 {
				sb.WriteString(strings.Repeat(" ", width[i]-utf8.RuneCountInString(c)+2))
			}
		}
		fmt.Fprintln(w, sb.String())
	}
	line(head)
	for _, r := range rows {
		line(r)
	}
}

// renderList prints the elements as a table of the columns.
func renderList(w io.Writer, items []any, cols []Col) {
	if len(items) == 0 {
		fmt.Fprintln(w, "(none)")
		return
	}
	if len(cols) == 0 {
		cols = guessCols(items)
	}
	head := make([]string, len(cols))
	for i, c := range cols {
		head[i] = strings.ToUpper(c.Head)
	}
	rows := make([][]string, len(items))
	for i, it := range items {
		rows[i] = make([]string, len(cols))
		for j, c := range cols {
			rows[i][j] = cell(lookup(it, c.Path), c.Fmt)
		}
	}
	printTable(w, head, rows)
}

// renderDetail prints one object as "name  value" lines.
func renderDetail(w io.Writer, obj map[string]any, cols []Col) {
	if len(cols) == 0 {
		// No columns of its own: every member, a nested object as its own members
		// (a dotted head), so that nothing is cut off at 70 characters.
		var heads, vals []string
		flattenDetail("", obj, &heads, &vals)
		width := 0
		for _, h := range heads {
			if n := utf8.RuneCountInString(h); n > width {
				width = n
			}
		}
		for i, h := range heads {
			fmt.Fprintf(w, "%-*s  %s\n", width, h, vals[i])
		}
		return
	}
	width := 0
	for _, c := range cols {
		if n := utf8.RuneCountInString(c.Head); n > width {
			width = n
		}
	}
	for _, c := range cols {
		fmt.Fprintf(w, "%-*s  %s\n", width, c.Head, cell(lookup(obj, c.Path), c.Fmt))
	}
}

// detailLimit is the most characters of one member of a detail view (a long list of objects is cut there and says so).
const detailLimit = 2000

// flattenDetail lists the members of an object; a member that is an object
// (not empty) is listed through its own members as "parent.child".
func flattenDetail(prefix string, obj map[string]any, heads, vals *[]string) {
	for _, k := range sortedKeys(obj) {
		v := obj[k]
		if m, ok := v.(map[string]any); ok && len(m) > 0 {
			flattenDetail(prefix+k+".", m, heads, vals)
			continue
		}
		*heads = append(*heads, prefix+k)
		s, cut := cellCut(v, "")
		if cut {
			// a list of objects: the document, not the first 67 characters, but not without a bound either
			if b, err := json.Marshal(v); err == nil {
				s = string(b)
				if r := []rune(s); len(r) > detailLimit {
					s = string(r[:detailLimit]) + fmt.Sprintf("... (%d more characters; --json prints all of it)", len(r)-detailLimit)
				}
			}
		}
		*vals = append(*vals, s)
	}
}

// guessCols is used when a list has no columns of its own: the scalar members
// that every element has, "id" and "name" first, at most eight.
func guessCols(items []any) []Col {
	first, _ := items[0].(map[string]any)
	var cols []Col
	add := func(k string) {
		switch first[k].(type) {
		case map[string]any, []any:
			return
		}
		for _, c := range cols {
			if c.Path == k {
				return
			}
		}
		cols = append(cols, Col{Head: k, Path: k})
	}
	for _, k := range []string{"id", "name"} {
		if _, ok := first[k]; ok {
			add(k)
		}
	}
	for _, k := range sortedKeys(first) {
		if len(cols) < 8 {
			add(k)
		}
	}
	return cols
}

// writeJSON prints a JSON document indented; an empty body prints nothing.
func writeJSON(w io.Writer, body []byte) {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return
	}
	var buf bytes.Buffer
	if json.Indent(&buf, body, "", "  ") != nil {
		w.Write(append(body, '\n')) //nolint:errcheck
		return
	}
	buf.WriteByte('\n')
	w.Write(buf.Bytes()) //nolint:errcheck
}

// decode reads a JSON body into a generic value with numbers kept as text.
func decode(body []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

// marshalJSON encodes a decoded value (numbers stay as they were read).
func marshalJSON(v any) ([]byte, error) { return json.Marshal(v) }

// sanitize removes the control characters of a text that came from the server (the escape
// sequences of a terminal among them), except the new line and the tab: a hostile or broken
// server must not be able to write to the operator's terminal.
func sanitize(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// alertCounts shows the open alert counts of the overview as "critical 1, warning 2, info 0". When the count of a server is missing
// (partial) the line says so and names the servers, because the numbers may then be too low.
func alertCounts(m map[string]any) string {
	n := func(k string) string {
		if x, ok := m[k].(json.Number); ok {
			return x.String()
		}
		return "-"
	}
	s := "critical " + n("critical") + ", warning " + n("warning") + ", info " + n("info")
	if p, _ := m["partial"].(bool); !p {
		return s
	}
	var names []string
	if l, ok := m["missingServers"].([]any); ok {
		for _, e := range l {
			if o, ok := e.(map[string]any); ok {
				if id, ok := o["serverId"].(string); ok && id != "" {
					names = append(names, cell(id, ""))
				}
			}
		}
	}
	if len(names) == 0 {
		return s + " (partial: the count of a server is missing)"
	}
	return s + " (partial: no count from " + strings.Join(names, ", ") + ")"
}
