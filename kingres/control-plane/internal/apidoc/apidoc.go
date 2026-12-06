// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package apidoc holds the OpenAPI document of the build (kingres/api/openapi.yaml) so that kingresd can serve the file of its own
// version (issue 61, ADR 0071).
//
// The file lies outside the Go module, which an embed pattern cannot reach, so "go generate ./internal/contract" writes a deterministic
// gzip copy of it into this package (openapi.yaml.gz) and this package embeds that copy. A test compares the decompressed bytes with the
// file, so a copy that was not regenerated fails the first test run.
package apidoc

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"

	_ "embed" // the compressed document

	"go.yaml.in/yaml/v3"
)

// FileName is the name of the embedded copy, beside this file.
const FileName = "openapi.yaml.gz"

//go:embed openapi.yaml.gz
var gz []byte

// Kind names a representation of the document.
type Kind string

// The representations that are served.
const (
	KindYAML Kind = "yaml"
	KindJSON Kind = "json"
)

// Normalize returns the document with LF line endings: a checkout on Windows may hold CRLF, and the embedded copy is always LF.
func Normalize(doc []byte) []byte {
	return bytes.ReplaceAll(doc, []byte("\r\n"), []byte("\n"))
}

// Compress returns the gzip copy of doc (after Normalize) that is checked in: level 9 and a fixed header (no file name, modification
// time zero, operating system unknown), so that one input gives one output on every machine.
func Compress(doc []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, flate.BestCompression)
	if err != nil {
		return nil, err
	}
	// The zero Header carries no name, comment or time; the OS byte is 255 (unknown).
	if _, err := zw.Write(Normalize(doc)); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// rep is one representation, built once.
type rep struct {
	plain []byte
	gz    []byte // compressed variant (the embedded bytes for YAML)
	etag  string
	etagZ string
	err   error
}

var (
	yamlOnce, jsonOnce sync.Once
	yamlRep, jsonRep   rep
)

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func buildYAML() {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		yamlRep.err = err
		return
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		yamlRep.err = err
		return
	}
	yamlRep = rep{plain: plain, gz: gz, etag: `"sha256-` + digest(plain) + `"`, etagZ: `"sha256-` + digest(gz) + `-gzip"`}
}

func buildJSON() {
	y := yamlRep
	if y.err != nil {
		jsonRep.err = y.err
		return
	}
	plain, err := YAMLToJSON(y.plain)
	if err != nil {
		jsonRep.err = err
		return
	}
	z, err := gzipBytes(plain)
	if err != nil {
		jsonRep.err = err
		return
	}
	jsonRep = rep{plain: plain, gz: z, etag: `"sha256-` + digest(plain) + `"`, etagZ: `"sha256-` + digest(z) + `-gzip"`}
}

func gzipBytes(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, flate.BestCompression)
	if err != nil {
		return nil, err
	}
	if _, err := zw.Write(b); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func get(k Kind) (*rep, error) {
	yamlOnce.Do(buildYAML)
	if k == KindYAML {
		return &yamlRep, yamlRep.err
	}
	jsonOnce.Do(buildJSON)
	return &jsonRep, jsonRep.err
}

// YAML returns the document of record, decompressed once on first use. The slice is shared: callers must not change it.
func YAML() ([]byte, error) { return Plain(KindYAML) }

// JSON returns the document converted once to JSON. The slice is shared: callers must not change it.
func JSON() ([]byte, error) { return Plain(KindJSON) }

// Plain returns the uncompressed bytes of a representation.
func Plain(k Kind) ([]byte, error) {
	r, err := get(k)
	if err != nil {
		return nil, err
	}
	return r.plain, nil
}

// Gzip returns the compressed bytes of a representation; for YAML they are the embedded bytes as they are.
func Gzip(k Kind) ([]byte, error) {
	r, err := get(k)
	if err != nil {
		return nil, err
	}
	return r.gz, nil
}

// ETag returns the strong validator (with quotes) of a representation: "sha256-<hex of the bytes>", with the suffix "-gzip" and the digest
// of the compressed bytes for the gzip variant.
func ETag(k Kind, gzipped bool) (string, error) {
	r, err := get(k)
	if err != nil {
		return "", err
	}
	if gzipped {
		return r.etagZ, nil
	}
	return r.etag, nil
}

var versionRe = regexp.MustCompile(`(?m)^info:\s*\n(?:[ \t]+.*\n|\s*\n)*?[ \t]+version:[ \t]*"?([0-9]+\.[0-9]+\.[0-9]+)"?[ \t]*\r?$`)

// Revision returns info.version of the embedded document.
func Revision() (string, error) {
	y, err := YAML()
	if err != nil {
		return "", err
	}
	m := versionRe.FindSubmatch(y)
	if m == nil {
		return "", fmt.Errorf("info.version not found in the embedded document")
	}
	return string(m[1]), nil
}

// YAMLToJSON converts a YAML document to JSON with the keys in the order of the file. Timestamps stay the text of the file, so the JSON
// parsed equals the YAML parsed as plain data.
func YAMLToJSON(doc []byte) ([]byte, error) {
	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(doc))
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("not a single YAML document")
	}
	if root.Kind != yaml.DocumentNode || len(root.Content) != 1 {
		return nil, fmt.Errorf("not a single YAML document")
	}
	var buf bytes.Buffer
	if err := writeNode(&buf, root.Content[0]); err != nil {
		return nil, err
	}
	buf.WriteByte('\n')
	return buf.Bytes(), nil
}

func writeNode(buf *bytes.Buffer, n *yaml.Node) error {
	switch n.Kind {
	case yaml.AliasNode:
		return writeNode(buf, n.Alias)
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; k.Tag == "!!merge" || (k.Kind == yaml.ScalarNode && k.Value == "<<" && k.Style == 0) {
				return fmt.Errorf("line %d: the YAML merge key << is not supported (the contract does not use it)", k.Line)
			}
		}
		buf.WriteByte('{')
		for i := 0; i+1 < len(n.Content); i += 2 {
			if i > 0 {
				buf.WriteByte(',')
			}
			k, err := json.Marshal(n.Content[i].Value)
			if err != nil {
				return err
			}
			buf.Write(k)
			buf.WriteByte(':')
			if err := writeNode(buf, n.Content[i+1]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	case yaml.SequenceNode:
		buf.WriteByte('[')
		for i, c := range n.Content {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeNode(buf, c); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case yaml.ScalarNode:
		if n.Tag == "!!timestamp" || n.Tag == "!!binary" {
			b, _ := json.Marshal(n.Value)
			buf.Write(b)
			return nil
		}
		var v any
		if err := n.Decode(&v); err != nil {
			return err
		}
		b, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("line %d: %w", n.Line, err)
		}
		buf.Write(b)
	default:
		return fmt.Errorf("line %d: unexpected YAML node", n.Line)
	}
	return nil
}

// IsGzip reports whether the Accept-Encoding header value accepts gzip (a "gzip" or "*" token whose quality is not 0).
func IsGzip(acceptEncoding string) bool {
	explicit, star := -1, false // explicit: -1 not named, 0 refused, 1 accepted
	for _, part := range strings.Split(acceptEncoding, ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		name := strings.ToLower(strings.TrimSpace(fields[0]))
		if name != "gzip" && name != "*" {
			continue
		}
		q := "1"
		for _, f := range fields[1:] {
			f = strings.TrimSpace(f)
			if strings.HasPrefix(strings.ToLower(f), "q=") {
				q = strings.TrimSpace(f[2:])
			}
		}
		ok := true
		if v, err := strconv.ParseFloat(q, 64); err != nil || v <= 0 {
			ok = false
		}
		if name == "gzip" {
			explicit = 0
			if ok {
				explicit = 1
			}
		} else if ok {
			star = true
		}
	}
	// An explicit gzip entry decides, whatever order it has against "*".
	if explicit >= 0 {
		return explicit == 1
	}
	return star
}
