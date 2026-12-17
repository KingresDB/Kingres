// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package mcpcatalog holds the description of the REST operations that the MCP
// server of kingres-cli gives to an agent: the summary and description of every
// operation, its parameters, the schema of its request body, the content types
// of its answers, and the schemas of the contract that those refer to.
//
// The catalog is made from kingres/api/openapi.yaml by "go generate
// ./internal/mcpserver" and embedded there as catalog.json.gz, so that the
// kingres-cli binary links no YAML parser (DEPENDENCIES.md). Build is what the
// generator and the test that keeps the embedded copy current both call; Load is
// what the binary calls.
package mcpcatalog

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Catalog is the whole catalog.
type Catalog struct {
	// Revision is info.version of the contract it was made from.
	Revision string `json:"revision"`
	// Operations is keyed by operationId.
	Operations map[string]*Operation `json:"operations"`
	// Schemas are the schemas of components/schemas, as written in the contract
	// (with their $ref members pointing to "#/components/schemas/NAME").
	Schemas map[string]any `json:"schemas"`
}

// Operation is the description of one operation.
type Operation struct {
	Summary     string      `json:"summary,omitempty"`
	Description string      `json:"description,omitempty"`
	Tags        []string    `json:"tags,omitempty"`
	Parameters  []Parameter `json:"parameters,omitempty"`
	// RequestBody is nil for an operation that takes no body.
	RequestBody *Body `json:"requestBody,omitempty"`
	// Responses maps the status codes of success (2xx) to their description and content types.
	Responses map[string]Response `json:"responses,omitempty"`
}

// Parameter is a path or query parameter.
type Parameter struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	Schema      any    `json:"schema,omitempty"`
}

// Body is a request body.
type Body struct {
	Required bool `json:"required,omitempty"`
	// ContentTypes are the media types the operation accepts, sorted.
	ContentTypes []string `json:"contentTypes"`
	// Schema is the schema of the application/json body, or nil.
	Schema any `json:"schema,omitempty"`
}

// Response is an answer of success.
type Response struct {
	Description  string   `json:"description,omitempty"`
	ContentTypes []string `json:"contentTypes,omitempty"`
}

// JSONBody reports whether the operation takes a JSON body (or none).
func (o *Operation) JSONBody() bool {
	if o.RequestBody == nil {
		return true
	}
	for _, c := range o.RequestBody.ContentTypes {
		if c == "application/json" {
			return true
		}
	}
	return false
}

// JSONAnswer reports whether every answer of success is JSON or empty.
func (o *Operation) JSONAnswer() bool {
	for _, r := range o.Responses {
		for _, c := range r.ContentTypes {
			if c != "application/json" && c != "application/problem+json" {
				return false
			}
		}
	}
	return true
}

// Build makes the catalog from the contract, given as JSON-compatible values
// (map[string]any, []any, string, numbers, bool, nil), and returns it as the
// deterministic gzip-compressed JSON that is embedded.
func Build(raw map[string]any) ([]byte, error) {
	c, err := build(raw)
	if err != nil {
		return nil, err
	}
	js, err := json.Marshal(c) // map keys are sorted by encoding/json: the output is deterministic
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	// The header carries no name and no time, so the same contract gives the same bytes.
	if _, err := zw.Write(js); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Load reads an embedded catalog.
func Load(gz []byte) (*Catalog, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, fmt.Errorf("the MCP catalog is not gzip: %w", err)
	}
	js, err := io.ReadAll(io.LimitReader(zr, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("reading the MCP catalog: %w", err)
	}
	var c Catalog
	if err := json.Unmarshal(js, &c); err != nil {
		return nil, fmt.Errorf("decoding the MCP catalog: %w", err)
	}
	return &c, nil
}

var methods = []string{"get", "put", "post", "delete", "patch"}

func build(raw map[string]any) (*Catalog, error) {
	info, _ := raw["info"].(map[string]any)
	rev, _ := info["version"].(string)
	if rev == "" {
		return nil, fmt.Errorf("the contract has no info.version")
	}
	comps, _ := raw["components"].(map[string]any)
	c := &Catalog{Revision: rev, Operations: map[string]*Operation{}, Schemas: map[string]any{}}
	if s, ok := comps["schemas"].(map[string]any); ok {
		for k, v := range s {
			c.Schemas[k] = v
		}
	}
	paths, _ := raw["paths"].(map[string]any)
	pathNames := make([]string, 0, len(paths))
	for p := range paths {
		pathNames = append(pathNames, p)
	}
	sort.Strings(pathNames)
	for _, p := range pathNames {
		item, _ := paths[p].(map[string]any)
		shared := asSlice(item["parameters"])
		for _, m := range methods {
			opRaw, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			id, _ := opRaw["operationId"].(string)
			if id == "" {
				return nil, fmt.Errorf("%s %s has no operationId", strings.ToUpper(m), p)
			}
			op := &Operation{}
			op.Summary, _ = opRaw["summary"].(string)
			op.Description = strings.TrimSpace(str(opRaw["description"]))
			for _, t := range asSlice(opRaw["tags"]) {
				if s, ok := t.(string); ok {
					op.Tags = append(op.Tags, s)
				}
			}
			params, err := parameters(comps, append(append([]any{}, shared...), asSlice(opRaw["parameters"])...))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", id, err)
			}
			op.Parameters = params
			if rb, ok := opRaw["requestBody"]; ok {
				b, err := body(comps, rb)
				if err != nil {
					return nil, fmt.Errorf("%s: %w", id, err)
				}
				op.RequestBody = b
			}
			op.Responses = map[string]Response{}
			resps, _ := opRaw["responses"].(map[string]any)
			for code, r := range resps {
				if !strings.HasPrefix(code, "2") {
					continue
				}
				rr, err := resolve(comps, r, "responses")
				if err != nil {
					return nil, fmt.Errorf("%s: %w", id, err)
				}
				m, _ := rr.(map[string]any)
				resp := Response{Description: strings.TrimSpace(str(m["description"]))}
				if content, ok := m["content"].(map[string]any); ok {
					resp.ContentTypes = sortedKeys(content)
				}
				op.Responses[code] = resp
			}
			if _, dup := c.Operations[id]; dup {
				return nil, fmt.Errorf("operationId %s is used twice", id)
			}
			c.Operations[id] = op
		}
	}
	return c, nil
}

// parameters resolves the parameters, the later ones (of the operation) replacing
// the earlier ones (of the path) of the same name and place.
func parameters(comps map[string]any, list []any) ([]Parameter, error) {
	var out []Parameter
	index := map[string]int{}
	for _, p := range list {
		rp, err := resolve(comps, p, "parameters")
		if err != nil {
			return nil, err
		}
		m, _ := rp.(map[string]any)
		in := str(m["in"])
		if in != "path" && in != "query" {
			continue // headers and cookies are the client's business, not the agent's
		}
		req, _ := m["required"].(bool)
		par := Parameter{Name: str(m["name"]), In: in, Required: req || in == "path", Description: strings.TrimSpace(str(m["description"])), Schema: m["schema"]}
		key := in + "\x00" + par.Name
		if i, ok := index[key]; ok {
			out[i] = par
			continue
		}
		index[key] = len(out)
		out = append(out, par)
	}
	return out, nil
}

func body(comps map[string]any, rb any) (*Body, error) {
	r, err := resolve(comps, rb, "requestBodies")
	if err != nil {
		return nil, err
	}
	m, _ := r.(map[string]any)
	req, _ := m["required"].(bool)
	b := &Body{Required: req}
	content, _ := m["content"].(map[string]any)
	b.ContentTypes = sortedKeys(content)
	if js, ok := content["application/json"].(map[string]any); ok {
		b.Schema = js["schema"]
	}
	return b, nil
}

// resolve follows a $ref into components/<kind>.
func resolve(comps map[string]any, v any, kind string) (any, error) {
	for i := 0; i < 8; i++ {
		m, ok := v.(map[string]any)
		if !ok {
			return v, nil
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return v, nil
		}
		prefix := "#/components/" + kind + "/"
		if !strings.HasPrefix(ref, prefix) {
			return nil, fmt.Errorf("the reference %s is not one of components/%s", ref, kind)
		}
		group, _ := comps[kind].(map[string]any)
		next, ok := group[strings.TrimPrefix(ref, prefix)]
		if !ok {
			return nil, fmt.Errorf("the reference %s does not exist", ref)
		}
		v = next
	}
	return nil, fmt.Errorf("the references of components/%s go round", kind)
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// SchemaRefs returns the names of the schemas that v refers to directly
// ("#/components/schemas/NAME"), sorted and without repeats.
func SchemaRefs(v any) []string {
	set := map[string]bool{}
	var walk func(any)
	walk = func(x any) {
		switch t := x.(type) {
		case map[string]any:
			if r, ok := t["$ref"].(string); ok && strings.HasPrefix(r, "#/components/schemas/") {
				set[strings.TrimPrefix(r, "#/components/schemas/")] = true
			}
			for _, e := range t {
				walk(e)
			}
		case []any:
			for _, e := range t {
				walk(e)
			}
		}
	}
	walk(v)
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
