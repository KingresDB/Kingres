// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"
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
	if err := checkSecretMode(dir, st); err != nil {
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
	if err := checkSecretLinks(f); err != nil {
		return "", fmt.Errorf("the secret %q: %w", name, err)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSecretFile+1))
	if err != nil {
		return "", fmt.Errorf("the secret %q cannot be read", name)
	}
	if len(b) > maxSecretFile {
		return "", fmt.Errorf("the secret %q is larger than %d KiB", name, maxSecretFile>>10)
	}
	s := strings.TrimRight(fileText(b), "\r\n")
	if s == "" {
		return "", fmt.Errorf("the secret %q is empty", name)
	}
	return s, nil
}

// fileText reads the bytes of a secret file as text: a UTF-8 byte order mark is dropped, and a file in UTF-16 (what
// Windows PowerShell 5.1 writes with Out-File) is decoded, as kingres-cli does for a token file.
func fileText(b []byte) string {
	switch {
	case len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf:
		return string(b[3:])
	case len(b) >= 2 && ((b[0] == 0xff && b[1] == 0xfe) || (b[0] == 0xfe && b[1] == 0xff)):
		le := b[0] == 0xff
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			if le {
				u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
			} else {
				u = append(u, uint16(b[i+1])|uint16(b[i])<<8)
			}
		}
		return string(utf16.Decode(u))
	}
	return string(b)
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
// in clear unless the policy allows it. A reference is taken only in the place of a member the schema of the
// operation DECLARES and that holds a secret (writeOnly or format password in the schema, or a name such as password
// or clientKey). A key the agent invented in a free-form object, a description or a name the server shows again would
// hand the content of the file to the agent, so there it is refused.
func prepareBody(body any, schema any, schemas map[string]any, p Policy) (preparedBody, error) {
	v := schemaView{schemas: schemas}
	var out preparedBody
	var walk func(val any, sch []map[string]any, at string, secretHere, container bool) (any, error)
	walk = func(val any, sch []map[string]any, at string, secretHere, container bool) (any, error) {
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
				// A member is a secret by its name (password, token, ...) or by its schema (writeOnly, format password).
				secret := secretName(k)
				// A reference {"$secret": ...} is taken only where the schema DECLARES the member (ms is not empty)
				// and it holds a secret. A key the agent chose in a free-form object (additionalProperties, a map of
				// notes) is declared by nothing: the server may show it again, and the name alone does not make it a
				// secret.
				for _, s := range ms {
					if isSecretSchema(s) {
						secret = true
					}
					// A list whose items are secrets (a list of keys) is a secret member.
					for _, it := range v.items(s, 0) {
						if isSecretSchema(it) {
							secret = true
						}
					}
				}
				declaredSecret := len(ms) > 0 && secret
				// A declared free-form object named credentials or secrets (the credentials of an anchor target) holds
				// secrets only: every member inside it is one, though no schema names it. Elsewhere the agent's own keys
				// stay refused.
				if container {
					secret, declaredSecret = true, true
				}
				inner := container || (len(ms) > 0 && secretContainerName(k) && freeFormObject(ms))
				if secret && !p.AllowInlineSecrets && hasInlineText(t[k]) {
					return nil, fmt.Errorf("%s/%s is a secret: do not write it in the arguments, put it in a file of the secret directory and send {\"$secret\": \"FILE\"} (or start the MCP server with --allow-inline-secrets)", at, k)
				}
				nv, err := walk(t[k], ms, at+"/"+k, declaredSecret, inner)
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
				nv, err := walk(e, is, fmt.Sprintf("%s/%d", at, i), secretHere, container)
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
	b, err := walk(body, root, "body", false, false)
	out.body = b
	return out, err
}

// secretContainerName reports whether a member is named as a container of secrets.
func secretContainerName(k string) bool {
	k = strings.ToLower(k)
	return k == "credentials" || k == "secrets"
}

// freeFormObject reports whether one of the schemas is an object that takes any member (additionalProperties true).
func freeFormObject(ms []map[string]any) bool {
	for _, m := range ms {
		if ap, ok := m["additionalProperties"].(bool); ok && ap && m["type"] == "object" {
			return true
		}
	}
	return false
}

// hasInlineText reports whether a value holds a non-empty string that is not a {"$secret": ...} reference: a string,
// or an array or an object with one inside. A number or a flag is no text (hasPassword is a flag).
func hasInlineText(v any) bool {
	if _, ok := secretRef(v); ok {
		return false
	}
	switch t := v.(type) {
	case string:
		return t != ""
	case []any:
		for _, e := range t {
			if hasInlineText(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range t {
			if hasInlineText(e) {
				return true
			}
		}
	}
	return false
}

// secretForms are the ways a secret can be written in a JSON text: as it is, and escaped as a JSON string (with and
// without the HTML escapes of encoding/json), so that a secret with a quote, a backslash, a line end (a PEM key),
// '&', '<', '>' or a non-ASCII letter is found in an answer that repeats it.
func secretForms(v string) []string {
	forms := []string{v}
	for _, html := range []bool{true, false} {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(html)
		if enc.Encode(v) != nil {
			continue
		}
		q := strings.TrimSuffix(buf.String(), "\n")
		if len(q) >= 2 {
			if in := q[1 : len(q)-1]; in != v {
				forms = append(forms, in)
			}
		}
	}
	// A line end of a file is a CRLF on Windows; the answer may hold the text with either.
	if strings.Contains(v, "\n") {
		forms = append(forms, strings.ReplaceAll(v, "\n", "\r\n"))
	}
	return forms
}

// hideSecrets replaces in a text every secret the call sent, should the server have repeated one. It is applied to
// the raw answer, before the answer is indented and cleaned, and again to the text that is returned. A secret of fewer
// than 4 bytes is not hidden: it would match words that are not the secret (the guide says so).
func hideSecrets(text string, values []string, names []string) string {
	for i, v := range values {
		if len(v) < 4 {
			continue
		}
		for _, f := range secretForms(v) {
			text = strings.ReplaceAll(text, f, "[secret "+names[i]+"]")
		}
	}
	return text
}
