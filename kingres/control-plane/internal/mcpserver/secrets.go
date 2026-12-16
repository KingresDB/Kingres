// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpserver

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// secretNameRe is the name of a file of the secret directory: no path, no leading dot.
var secretNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// maxSecretFile is the largest secret file that is read (a PEM chain fits).
const maxSecretFile = 64 << 10

// secretNames are member names that hold a secret even where the schema does not say writeOnly.
var secretNames = map[string]bool{
	"password": true, "passphrase": true, "passwordverifier": true, "secretaccesskey": true, "privatekey": true,
	"clientkey": true, "setuptoken": true, "token": true, "secret": true, "bindpassword": true,
}

// secretRef returns the name of a {"$secret": "NAME"} value.
func secretRef(v any) (string, bool) {
	m, ok := v.(map[string]any)
	if !ok || len(m) != 1 {
		return "", false
	}
	s, ok := m["$secret"].(string)
	return s, ok
}

// readSecret reads a file of the secret directory. The content is the secret, without the line ends at its end.
func readSecret(dir, name string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("the agent named the secret %q, but the MCP server was started without --secret-dir", name)
	}
	if !secretNameRe.MatchString(name) {
		return "", fmt.Errorf("%q is not the name of a file of the secret directory (letters, digits, '.', '_', '-'; no path)", name)
	}
	p := filepath.Join(dir, name)
	st, err := os.Lstat(p)
	if err != nil {
		return "", fmt.Errorf("the secret %q: %w", name, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("the secret %q is not a regular file (a link or a directory is not read)", name)
	}
	if err := checkSecretMode(st); err != nil {
		return "", fmt.Errorf("the secret %q: %w", name, err)
	}
	f, err := os.Open(p) //nolint:gosec // the name is checked above and the directory is the operator's
	if err != nil {
		return "", fmt.Errorf("the secret %q: %w", name, err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	if err != nil {
		return "", fmt.Errorf("the secret %q: %w", name, err)
	}
	if len(b) > maxSecretFile {
		return "", fmt.Errorf("the secret %q is larger than %d KiB", name, maxSecretFile>>10)
	}
	s := strings.TrimRight(string(b), "\r\n")
	if s == "" {
		return "", fmt.Errorf("the secret %q is empty", name)
	}
	return s, nil
}

// schemaView finds the schemas of the members of an object schema, following $ref, allOf, oneOf and anyOf.
type schemaView struct {
	schemas map[string]any
}

func (v schemaView) deref(s any) map[string]any {
	for i := 0; i < 16; i++ {
		m, ok := s.(map[string]any)
		if !ok {
			return nil
		}
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		s = v.schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
	}
	return nil
}

// member returns the schemas a member of an object may have (several when the object is a oneOf).
func (v schemaView) member(obj any, name string, depth int) []map[string]any {
	m := v.deref(obj)
	if m == nil || depth > 8 {
		return nil
	}
	var out []map[string]any
	if props, ok := m["properties"].(map[string]any); ok {
		if p := v.deref(props[name]); p != nil {
			out = append(out, p)
		}
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		for _, s := range asList(m[k]) {
			out = append(out, v.member(s, name, depth+1)...)
		}
	}
	return out
}

// items returns the schemas of the items of an array schema.
func (v schemaView) items(arr any, depth int) []map[string]any {
	m := v.deref(arr)
	if m == nil || depth > 8 {
		return nil
	}
	var out []map[string]any
	if it := v.deref(m["items"]); it != nil {
		out = append(out, it)
	}
	for _, k := range []string{"allOf", "oneOf", "anyOf"} {
		for _, s := range asList(m[k]) {
			out = append(out, v.items(s, depth+1)...)
		}
	}
	return out
}

func asList(v any) []any {
	s, _ := v.([]any)
	return s
}

func isSecretSchema(s map[string]any) bool {
	if w, _ := s["writeOnly"].(bool); w {
		return true
	}
	f, _ := s["format"].(string)
	return f == "password"
}

// prepareBody replaces every {"$secret": "NAME"} with the content of the file, and refuses a secret member
// written in clear unless the policy allows it. It returns the body to send and the names of the secrets read.
func prepareBody(body any, schema any, schemas map[string]any, p Policy) (any, []string, error) {
	v := schemaView{schemas: schemas}
	var used []string
	var walk func(val any, sch []map[string]any, at string) (any, error)
	walk = func(val any, sch []map[string]any, at string) (any, error) {
		if name, ok := secretRef(val); ok {
			s, err := readSecret(p.SecretDir, name)
			if err != nil {
				return nil, err
			}
			used = append(used, name)
			return s, nil
		}
		switch t := val.(type) {
		case map[string]any:
			out := make(map[string]any, len(t))
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				var ms []map[string]any
				for _, s := range sch {
					ms = append(ms, v.member(s, k, 0)...)
				}
				secret := secretNames[strings.ToLower(k)]
				for _, s := range ms {
					secret = secret || isSecretSchema(s)
				}
				if s, ok := t[k].(string); ok && secret && s != "" && !p.AllowInlineSecrets {
					return nil, fmt.Errorf("%s/%s is a secret: do not write it in the arguments, put it in a file of the secret directory and send {\"$secret\": \"FILE\"} (or start the MCP server with --allow-inline-secrets)", at, k)
				}
				nv, err := walk(t[k], ms, at+"/"+k)
				if err != nil {
					return nil, err
				}
				out[k] = nv
			}
			return out, nil
		case []any:
			var is []map[string]any
			for _, s := range sch {
				is = append(is, v.items(s, 0)...)
			}
			out := make([]any, len(t))
			for i, e := range t {
				nv, err := walk(e, is, fmt.Sprintf("%s/%d", at, i))
				if err != nil {
					return nil, err
				}
				out[i] = nv
			}
			return out, nil
		}
		return val, nil
	}
	var root []map[string]any
	if m := v.deref(schema); m != nil {
		root = []map[string]any{m}
	}
	out, err := walk(body, root, "body")
	return out, used, err
}

// hasSecretRef reports whether a value names a secret anywhere.
func hasSecretRef(v any) bool {
	if _, ok := secretRef(v); ok {
		return true
	}
	switch t := v.(type) {
	case map[string]any:
		for _, e := range t {
			if hasSecretRef(e) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if hasSecretRef(e) {
				return true
			}
		}
	}
	return false
}
