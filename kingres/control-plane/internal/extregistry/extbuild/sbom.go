// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SBOMInput is what the build knows besides the recipe.
type SBOMInput struct {
	// Stage is the folder of the extension in the staged tree (stage/extensions/<name>); its files are listed with their digests.
	Stage string
	// ABI is the combined ABI digest of the installation the extension was built against.
	ABI string
	// Compiler is the first line of "cc --version"; PGVersion is "pg_config --version".
	Compiler  string
	PGVersion string
	// Needed are the shared libraries (DT_NEEDED) of the built libraries.
	Needed []string
	// Epoch is SOURCE_DATE_EPOCH; 0 leaves the timestamp out, so that the SBOM of a build is the same bytes as the SBOM of another build of the same inputs.
	Epoch int64
	// Unpinned: the build was allowed to differ from the registry (KINGRES_EXT_ALLOW_UNPINNED); the SBOM says so and the check of an artifact refuses it.
	Unpinned bool
}

type bomHash struct {
	Alg     string `json:"alg"`
	Content string `json:"content"`
}

type bomProp struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type bomRef struct {
	Type    string `json:"type"`
	URL     string `json:"url"`
	Comment string `json:"comment,omitempty"`
}

type bomLicense struct {
	License struct {
		ID string `json:"id"`
	} `json:"license"`
}

type bomComponent struct {
	Type       string         `json:"type"`
	BOMRef     string         `json:"bom-ref,omitempty"`
	Name       string         `json:"name"`
	Version    string         `json:"version,omitempty"`
	PURL       string         `json:"purl,omitempty"`
	Licenses   []bomLicense   `json:"licenses,omitempty"`
	Hashes     []bomHash      `json:"hashes,omitempty"`
	ExtRefs    []bomRef       `json:"externalReferences,omitempty"`
	Properties []bomProp      `json:"properties,omitempty"`
	Components []bomComponent `json:"components,omitempty"`
}

type bomDependency struct {
	Ref       string   `json:"ref"`
	DependsOn []string `json:"dependsOn,omitempty"`
}

type bom struct {
	BOMFormat    string          `json:"bomFormat"`
	SpecVersion  string          `json:"specVersion"`
	SerialNumber string          `json:"serialNumber"`
	Version      int             `json:"version"`
	Metadata     map[string]any  `json:"metadata"`
	Components   []bomComponent  `json:"components"`
	Dependencies []bomDependency `json:"dependencies"`
}

// SBOM renders the CycloneDX 1.5 document of a built extension: the upstream component (its version, licence, the pinned source URL, commit and digest), the
// files it installs with their digests, the system libraries it depends on, and the facts of the build (PostgreSQL version, ABI digest, compiler).
func SBOM(s SourceFile, r Recipe, major int, in SBOMInput) ([]byte, error) {
	src, ok := s.For(major)
	if !ok {
		return nil, fmt.Errorf("%s has no source for PostgreSQL %d", s.Name, major)
	}
	files, err := ListFiles(in.Stage, r.Name, major)
	if err != nil {
		return nil, err
	}
	ref := fmt.Sprintf("pkg:generic/%s@%s", r.Name, src.Version)
	c := bomComponent{
		Type: "library", BOMRef: ref, Name: r.Name, Version: src.Version,
		PURL:   fmt.Sprintf("%s?download_url=%s", ref, src.URL),
		Hashes: []bomHash{{Alg: "SHA-256", Content: src.SHA256}},
		ExtRefs: []bomRef{
			{Type: "distribution", URL: src.URL},
			{Type: "vcs", URL: s.Homepage, Comment: "commit " + src.Commit},
			{Type: "website", URL: s.Homepage},
		},
		Properties: []bomProp{
			{Name: "kingres:extension", Value: r.Extension},
			{Name: "kingres:control-version", Value: src.ControlVersion},
			{Name: "kingres:postgresql-major", Value: fmt.Sprint(major)},
			{Name: "kingres:postgresql-version", Value: in.PGVersion},
			{Name: "kingres:abi-digest", Value: in.ABI},
			{Name: "kingres:compiler", Value: in.Compiler},
			{Name: "kingres:source-signature", Value: src.Signature},
			{Name: "kingres:matrix", Value: r.Matrix},
		},
	}
	if in.Unpinned {
		c.Properties = append(c.Properties, bomProp{Name: "kingres:unpinned", Value: "true"})
	}
	var lic bomLicense
	lic.License.ID = s.License
	c.Licenses = []bomLicense{lic}
	deps := bomDependency{Ref: ref}
	needed := append([]string(nil), in.Needed...)
	sort.Strings(needed)
	for _, n := range needed {
		nref := "system-library:" + n
		deps.DependsOn = append(deps.DependsOn, nref)
		c.Components = append(c.Components, bomComponent{Type: "library", BOMRef: nref, Name: n, Properties: []bomProp{{Name: "kingres:kind", Value: "run-time dependency (DT_NEEDED)"}}})
	}
	for _, f := range files {
		base := filepath.Base(strings.TrimPrefix(f.Path, "$extdir/"))
		c.Components = append(c.Components, bomComponent{
			Type: "file", BOMRef: "file:" + base, Name: base,
			Hashes:     []bomHash{{Alg: "SHA-256", Content: f.SHA256}},
			Properties: []bomProp{{Name: "kingres:registry-path", Value: f.Path}},
		})
	}
	// A serial number from the content, so that the same inputs give the same document.
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s %s\n", f.Path, f.SHA256)
	}
	fmt.Fprintf(h, "%s %s %s", src.SHA256, in.ABI, strings.Join(needed, ","))
	sum := h.Sum(nil)
	hx := hex.EncodeToString(sum)
	meta := map[string]any{
		"component": map[string]any{"type": "application", "name": "kingres", "description": "the KingresDB package that carries this extension"},
		"tools":     []map[string]string{{"name": "kingres extbuild"}},
	}
	if in.Epoch > 0 {
		meta["timestamp"] = time.Unix(in.Epoch, 0).UTC().Format(time.RFC3339)
	}
	b := bom{
		BOMFormat: "CycloneDX", SpecVersion: "1.5",
		SerialNumber: fmt.Sprintf("urn:uuid:%s-%s-%s-%s-%s", hx[0:8], hx[8:12], hx[12:16], hx[16:20], hx[20:32]),
		Version:      1, Metadata: meta, Components: []bomComponent{c}, Dependencies: []bomDependency{deps},
	}
	out, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
