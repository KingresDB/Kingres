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

// secretSuffixes end the names of the members that hold a secret even where the schema does not say writeOnly
// (password, newPassword, bindPassword, setupToken, secretAccessKey, ...). Only a string member is checked, so a flag
// such as hasPassword is not taken for a secret.
var secretSuffixes = []string{"password", "passphrase", "passwordverifier", "token", "secret", "secretaccesskey", "privatekey", "clientkey", "keytab"}

func secretName(k string) bool {
	k = strings.ToLower(k)
	for _, s := range secretSuffixes {
		if strings.HasSuffix(k, s) {
			return true
		}
	}
	return false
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
	// The errors name the secret and never the directory, nor the error of the system (it holds the path): the
	// agent reads them.
	st, err := os.Lstat(p)
	if err != nil {
		return "", fmt.Errorf("the secret %q cannot be read (no such file in the secret directory, or no permission)", name)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("the secret %q is not a regular file (a link or a directory is not read)", name)
	}
	if err := checkSecretMode(st); err != nil {
		return "", fmt.Errorf("the secret %q: %w", name, err)
	}
	f, err := os.Open(p) //nolint:gosec // the name is checked above and the directory is the operator's
	if err != nil {
		return "", fmt.Errorf("the secret %q cannot be read", name)
	}
	defer f.Close()
	// The file opened must be the file checked: a link put in its place between the two is refused.
	if fst, err := f.Stat(); err != nil || !os.SameFile(st, fst) {
		return "", fmt.Errorf("the secret %q changed while it was read; it is not used", name)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	if err != nil {
		return "", fmt.Errorf("the secret %q cannot be read", name)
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

// preparedBody is the body to send, with the secrets read from their files.
type preparedBody struct {
	body any
	// used are the names of the secret files read, for the log.
	used []string
	// values are their contents, which are hidden again in the answer of the server should it repeat them.
	values []string
}

// prepareBody replaces every {"$secret": "NAME"} with the content of the file, and refuses a secret member written
// in clear unless the policy allows it. A reference is taken only in the place of a member that holds a secret
// (writeOnly or format password in the schema, or a name such as password or clientKey): elsewhere, a description
// or a name the server shows again, it would hand the content of the file to the agent.
func prepareBody(body any, schema any, schemas map[string]any, p Policy) (preparedBody, error) {
	v := schemaView{schemas: schemas}
	var out preparedBody
	var walk func(val any, sch []map[string]any, at string, secretHere bool) (any, error)
	walk = func(val any, sch []map[string]any, at string, secretHere bool) (any, error) {
		if name, ok := secretRef(val); ok {
			if !secretHere {
				return nil, fmt.Errorf("%s is not a secret member: {\"$secret\": ...} is taken only where the schema asks for a password or a key", at)
			}
			s, err := readSecret(p.SecretDir, name)
			if err != nil {
				return nil, err
			}
			out.used = append(out.used, name)
			out.values = append(out.values, s)
			return s, nil
		}
		switch t := val.(type) {
		case map[string]any:
			res := make(map[string]any, len(t))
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
				secret := secretName(k)
				for _, s := range ms {
					secret = secret || isSecretSchema(s)
				}
				if s, ok := t[k].(string); ok && secret && s != "" && !p.AllowInlineSecrets {
					return nil, fmt.Errorf("%s/%s is a secret: do not write it in the arguments, put it in a file of the secret directory and send {\"$secret\": \"FILE\"} (or start the MCP server with --allow-inline-secrets)", at, k)
				}
				nv, err := walk(t[k], ms, at+"/"+k, secret)
				if err != nil {
					return nil, err
				}
				res[k] = nv
			}
			return res, nil
		case []any:
			var is []map[string]any
			for _, s := range sch {
				is = append(is, v.items(s, 0)...)
			}
			res := make([]any, len(t))
			for i, e := range t {
				nv, err := walk(e, is, fmt.Sprintf("%s/%d", at, i), secretHere)
				if err != nil {
					return nil, err
				}
				res[i] = nv
			}
			return res, nil
		}
		return val, nil
	}
	var root []map[string]any
	if m := v.deref(schema); m != nil {
		root = []map[string]any{m}
	}
	b, err := walk(body, root, "body", false)
	out.body = b
	return out, err
}

// hideSecrets replaces in a text every secret the call sent, should the server have repeated one.
func hideSecrets(text string, values []string, names []string) string {
	for i, v := range values {
		if len(v) >= 4 {
			text = strings.ReplaceAll(text, v, "[secret "+names[i]+"]")
		}
	}
	return text
}
