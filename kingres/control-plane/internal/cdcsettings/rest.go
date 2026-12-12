// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcsettings

import (
	"encoding/json"
	"strings"
)

// The REST document of the settings (contract 0.55.0, schema CdcSettings) groups the dotted names of the table: snapshot.*, cutover.* and drift.* are nested objects, the
// others are members of the document. The table stays the one list; these functions only change the shape.

// groups are the names of the nested objects.
var groups = map[string]bool{"snapshot": true, "cutover": true, "drift": true}

// Nest returns the settings as the nested document of the contract (host settings are not part of it).
func Nest(s Settings) map[string]any {
	out := map[string]any{}
	for _, st := range Table {
		if st.Host {
			continue
		}
		var v any
		switch st.Kind {
		case Bool:
			v = s.Bool(st.Name)
		case Enum:
			v = s.Text(st.Name)
		default:
			v = s.Int(st.Name)
		}
		if i := strings.IndexByte(st.Name, '.'); i > 0 {
			g, _ := out[st.Name[:i]].(map[string]any)
			if g == nil {
				g = map[string]any{}
				out[st.Name[:i]] = g
			}
			g[st.Name[i+1:]] = v
			continue
		}
		out[st.Name] = v
	}
	return out
}

// Flatten turns the nested update of the contract into the dotted names that Validate reads. A group that is not an object, or a name that is not in the table, is a field error
// with the path of the member ("/cdc/snapshot/chunkRows").
func Flatten(update map[string]json.RawMessage) (map[string]json.RawMessage, []FieldError) {
	flat := map[string]json.RawMessage{}
	var errs []FieldError
	for k, raw := range update {
		if !groups[k] {
			flat[k] = raw
			continue
		}
		var sub map[string]json.RawMessage
		if err := json.Unmarshal(raw, &sub); err != nil || sub == nil {
			errs = append(errs, FieldError{Field: k, Msg: "must be an object"})
			continue
		}
		for n, v := range sub {
			flat[k+"."+n] = v
		}
	}
	return flat, errs
}

// Path is the JSON pointer of a field name, for a problem answer: "snapshot.chunkRows" is "/cdc/snapshot/chunkRows".
func Path(name string) string {
	if name == "" {
		return "/cdc"
	}
	return "/cdc/" + strings.ReplaceAll(name, ".", "/")
}
