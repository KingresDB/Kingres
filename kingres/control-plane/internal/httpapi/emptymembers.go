// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/apidoc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A request is decoded into a struct whose optional members are plain strings and numbers, so a member that is sent as "" or 0 looks the same as one that is
// left out, and the default takes its place. The contract does not allow that: an enum without "", a string with minLength 1 and a number with a minimum of
// at least 1 are refused when they are present and empty. emptyMembers finds, for every operation, the members of its JSON body that the contract declares so,
// and checkEmptyMembers refuses them with a 400 that names the member.

// emptyMember is one such member: its JSON pointer and a short reason for the message.
type emptyMember struct {
	pointer []string
	reason  string
}

var (
	emptyMembersOnce sync.Once
	emptyMembers     map[string][]emptyMember
	// memberNames holds, for every operation with a JSON body, the names of the members that the contract declares, as a tree (a member that is an object has the tree of its own
	// members). The decoder reads a member whatever the case of its key, so the names are what the case of a key is checked against.
	memberNames map[string]*nameTree
)

// nameTree is the names of the members of an object schema; a member that is an object has its own tree.
type nameTree struct {
	names map[string]*nameTree
}

func loadEmptyMembers() {
	emptyMembers = map[string][]emptyMember{}
	memberNames = map[string]*nameTree{}
	b, err := apidoc.JSON()
	if err != nil {
		return
	}
	var doc map[string]any
	if json.Unmarshal(b, &doc) != nil {
		return
	}
	for _, pi := range obj(doc["paths"]) {
		for method, o := range obj(pi) {
			op := obj(o)
			id, _ := op["operationId"].(string)
			if id == "" || method == "parameters" {
				continue
			}
			rb := resolveRef(doc, obj(op["requestBody"]))
			schema := obj(obj(obj(rb["content"])["application/json"])["schema"])
			if len(schema) == 0 {
				continue
			}
			if found := walkEmptyMembers(doc, schema, nil, 0); len(found) > 0 {
				emptyMembers[id] = found
			}
			if t := walkMemberNames(doc, schema, 0); t != nil && len(t.names) > 0 {
				memberNames[id] = t
			}
		}
	}
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func resolveRef(doc, m map[string]any) map[string]any {
	for i := 0; i < 8 && m != nil; i++ {
		r, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		var cur any = doc
		for _, part := range strings.Split(strings.TrimPrefix(r, "#/"), "/") {
			cur = obj(cur)[part]
		}
		m = obj(cur)
	}
	return m
}

// walkEmptyMembers lists the members of an object schema (through allOf and nested objects, not through arrays) that must not be sent empty.
func walkEmptyMembers(doc, schema map[string]any, at []string, depth int) []emptyMember {
	schema = resolveRef(doc, schema)
	if schema == nil || depth > 4 {
		return nil
	}
	var out []emptyMember
	if all, ok := schema["allOf"].([]any); ok {
		for _, part := range all {
			out = append(out, walkEmptyMembers(doc, obj(part), at, depth+1)...)
		}
	}
	for name, p := range obj(schema["properties"]) {
		prop := resolveRef(doc, obj(p))
		if prop == nil {
			continue
		}
		path := append(slices.Clone(at), name)
		switch prop["type"] {
		case "string":
			if enum, ok := prop["enum"].([]any); ok && !slices.Contains(enum, any("")) {
				out = append(out, emptyMember{path, "must be one of the values of the contract"})
			} else if toFloat(prop["minLength"]) >= 1 {
				out = append(out, emptyMember{path, "must not be empty"})
			}
		case "integer", "number":
			if m, ok := prop["minimum"]; ok && toFloat(m) >= 1 {
				out = append(out, emptyMember{path, "must be at least " + strconv.FormatFloat(toFloat(m), 'f', -1, 64)})
			}
		case "object":
			out = append(out, walkEmptyMembers(doc, prop, path, depth+1)...)
		}
	}
	slices.SortFunc(out, func(a, b emptyMember) int {
		return strings.Compare(strings.Join(a.pointer, "/"), strings.Join(b.pointer, "/"))
	})
	return out
}

// walkMemberNames lists the names of the members of an object schema, through allOf and nested objects (not through arrays), to the same depth as walkEmptyMembers.
func walkMemberNames(doc, schema map[string]any, depth int) *nameTree {
	schema = resolveRef(doc, schema)
	if schema == nil || depth > 4 {
		return nil
	}
	t := &nameTree{names: map[string]*nameTree{}}
	if all, ok := schema["allOf"].([]any); ok {
		for _, part := range all {
			if sub := walkMemberNames(doc, obj(part), depth+1); sub != nil {
				for k, v := range sub.names {
					t.names[k] = v
				}
			}
		}
	}
	for name, p := range obj(schema["properties"]) {
		prop := resolveRef(doc, obj(p))
		var child *nameTree
		if prop != nil && prop["type"] == "object" {
			child = walkMemberNames(doc, prop, depth+1)
		}
		t.names[name] = child
	}
	return t
}

// member finds the value of the member name of a decoded JSON object the way encoding/json does: the key that is spelled exactly like it, else a key that differs only in case.
// It returns the key that was found, so that a caller can tell that the case differs.
func member(m map[string]any, name string) (value any, key string, found bool) {
	if v, ok := m[name]; ok {
		return v, name, true
	}
	var keys []string
	for k := range m {
		if strings.EqualFold(k, name) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, "", false
	}
	slices.Sort(keys)
	return m[keys[0]], keys[0], true
}

// checkMemberCase refuses a key that is the name of a member of the contract in another case ("MODE" for "mode"): encoding/json would read it as the member, and the
// contract names the members exactly. Keys that are not members at all are left to the decoder.
func checkMemberCase(body any, t *nameTree, at []string, errs *[]problem.FieldError) {
	m := obj(body)
	if m == nil || t == nil {
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		child, exact := t.names[k]
		if !exact {
			for name, c := range t.names {
				if strings.EqualFold(k, name) {
					*errs = append(*errs, problem.FieldError{Field: "/" + strings.Join(append(slices.Clone(at), k), "/"), Message: "the member is named " + strconv.Quote(name) + " in the contract; the case of its name must match", Code: "unknown_property"})
					child, exact = c, true
					break
				}
			}
			if !exact {
				continue
			}
		}
		checkMemberCase(m[k], child, append(slices.Clone(at), k), errs)
	}
}

// checkEmptyMembers refuses a body that sends an empty value for a member the contract does not allow empty.
func checkEmptyMembers(r *http.Request, raw []byte) *problem.Problem {
	emptyMembersOnce.Do(loadEmptyMembers)
	op := stateOf(r).operation
	members := emptyMembers[op]
	tree := memberNames[op]
	if len(members) == 0 && tree == nil {
		return nil
	}
	var body any
	if json.Unmarshal(raw, &body) != nil {
		return nil
	}
	var errs []problem.FieldError
	checkMemberCase(body, tree, nil, &errs)
	for _, m := range members {
		cur := body
		found := true
		for _, k := range m.pointer {
			// the decoder reads a member whatever the case of its key, so the check does too
			cur, _, found = member(obj(cur), k)
		}
		switch v := cur.(type) {
		case nil:
			// the members listed here are not nullable in the contract: a null that is sent is not "left out"
			if found {
				errs = append(errs, problem.FieldError{Field: "/" + strings.Join(m.pointer, "/"), Message: "must not be null; " + m.reason, Code: "out_of_range"})
			}
		case string:
			if v == "" {
				errs = append(errs, problem.FieldError{Field: "/" + strings.Join(m.pointer, "/"), Message: m.reason, Code: "out_of_range"})
			}
		case float64:
			if v == 0 {
				errs = append(errs, problem.FieldError{Field: "/" + strings.Join(m.pointer, "/"), Message: m.reason, Code: "out_of_range"})
			}
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return problem.Validation("The request has a member that is sent empty or spelled in another case than the contract.", errs...)
}

// toFloat reads a number of a JSON document decoded into any.
func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}
