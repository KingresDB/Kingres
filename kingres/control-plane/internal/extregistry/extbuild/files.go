// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

const (
	maxArchiveBytes   = 200 << 20
	maxArchiveEntries = 20000
)

// CheckArchive checks a downloaded source archive against its source.yaml entry: the SHA-256 of the file, the git commit that a git archive records in its
// header (GitHub and GitLab archives do), and that no entry can write outside the directory it is extracted to (absolute names, "..", devices, links that leave
// the tree). The archive is read, never extracted, here.
func CheckArchive(file string, src Source) error {
	raw, err := os.ReadFile(file) //nolint:gosec // a path given on the command line
	if err != nil {
		return err
	}
	if len(raw) > maxArchiveBytes {
		return fmt.Errorf("%s is larger than %d bytes", file, maxArchiveBytes)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != src.SHA256 {
		return fmt.Errorf("the archive has sha256 %s, the recipe pins %s", got, src.SHA256)
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("not a gzip archive: %w", err)
	}
	tr := tar.NewReader(io.LimitReader(zr, 4*maxArchiveBytes))
	var commit string
	n := 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("the archive is damaged: %w", err)
		}
		n++
		if n > maxArchiveEntries {
			return fmt.Errorf("the archive has more than %d entries", maxArchiveEntries)
		}
		if h.Typeflag == tar.TypeXGlobalHeader {
			if c, ok := h.PAXRecords["comment"]; ok {
				commit = c
			}
			continue
		}
		if err := safeEntry(h); err != nil {
			return err
		}
	}
	if commit != src.Commit {
		return fmt.Errorf("the archive was made from commit %q, the recipe pins %s", commit, src.Commit)
	}
	return nil
}

func safeEntry(h *tar.Header) error {
	name := path.Clean(strings.ReplaceAll(h.Name, `\`, "/"))
	if path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || strings.Contains(h.Name, "\x00") {
		return fmt.Errorf("the archive has an entry that leaves the directory: %q", h.Name)
	}
	switch h.Typeflag {
	case tar.TypeReg, tar.TypeDir, tar.TypeXHeader:
		return nil
	case tar.TypeSymlink, tar.TypeLink:
		// No link at all: a name check of a link target is lexical, and a link that was made earlier in the archive can lead a later entry out of the tree.
		return fmt.Errorf("the archive has a link (%q -> %q): the archives of the bundled extensions have none, and a link is refused", h.Name, h.Linkname)
	}
	return fmt.Errorf("the archive has an entry of a type that is not allowed (%q, type %q)", h.Name, string(h.Typeflag))
}

// FileList is the list of the files of a built extension with their digests.
type FileList []extregistry.BundledFile

// ListFiles reads the folder of an extension in the staged tree (stage/extensions/<name>): every file in it is a regular file (a link or a subdirectory is an
// error) and is listed with its SHA-256 and its registry path.
func ListFiles(dir, name string, major int, platform ...string) (FileList, error) {
	if !nameRE.MatchString(name) || major < 18 {
		return nil, errors.New("files needs -name and -major")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var l FileList
	for _, e := range ents {
		if !e.Type().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", filepath.Join(dir, e.Name()))
		}
		if !fileRE.MatchString(e.Name()) {
			return nil, fmt.Errorf("the file name %q is not allowed", e.Name())
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name())) //nolint:gosec // the staged folder
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		bf := extregistry.BundledFile{Major: major, Path: extregistry.ExtdirPrefix + name + "/" + e.Name(), SHA256: hex.EncodeToString(sum[:])}
		if len(platform) > 0 && platform[0] != extregistry.DefaultPlatform {
			bf.Platform = platform[0] // the default platform is written as no platform
		}
		l = append(l, bf)
	}
	sortFiles(l)
	return l, nil
}

func sortFiles(l FileList) {
	sort.Slice(l, func(i, j int) bool {
		if l[i].Platform != l[j].Platform {
			return l[i].Platform < l[j].Platform // the default platform (none) first
		}
		if l[i].Major != l[j].Major {
			return l[i].Major < l[j].Major
		}
		return l[i].Path < l[j].Path
	})
}

func fileLine(f extregistry.BundledFile) string {
	if f.Platform != "" {
		return fmt.Sprintf("      - {major: %d, path: %q, sha256: %q, platform: %q}\n", f.Major, f.Path, f.SHA256, f.Platform)
	}
	return fmt.Sprintf("      - {major: %d, path: %q, sha256: %q}\n", f.Major, f.Path, f.SHA256)
}

// YAML renders the list as the items of "files:" of a registry entry.
func (l FileList) YAML() string {
	var b strings.Builder
	for _, f := range l {
		b.WriteString(fileLine(f))
	}
	return b.String()
}

// WriteRegistryFiles replaces the files of the entry of the registry by the lists in the given files (the output of the "files" command, one per major). It
// changes only the "files:" block of that entry, as text, so that the comments and the layout of the file stay, and checks the result with the validation of
// the registry before it writes.
func WriteRegistryFiles(registry, name string, digestFiles []string) error {
	if registry == "" || len(digestFiles) == 0 || !nameRE.MatchString(name) {
		return errors.New("registry needs -registry, -name and at least one -digests")
	}
	var all FileList
	for _, df := range digestFiles {
		raw, err := os.ReadFile(df) //nolint:gosec // a path given on the command line
		if err != nil {
			return err
		}
		var l []extregistry.BundledFile
		d := yaml.NewDecoder(bytes.NewReader(raw))
		d.KnownFields(true)
		if err := d.Decode(&l); err != nil {
			return fmt.Errorf("%s: %w", df, err)
		}
		all = append(all, l...)
	}
	raw, err := os.ReadFile(registry) //nolint:gosec // a path given on the command line
	if err != nil {
		return err
	}
	// The sets of the other platforms (and majors) that the entry has stay: only the (major, platform) sets that are given are replaced.
	var cur extregistry.File
	if err := yaml.Unmarshal(raw, &cur); err != nil {
		return err
	}
	given := map[[2]string]bool{}
	for _, g := range all {
		given[[2]string{fmt.Sprint(g.Major), g.PlatformOf()}] = true
	}
	for _, e := range cur.Entries {
		if e.Name == name {
			for _, old := range e.Files {
				if !given[[2]string{fmt.Sprint(old.Major), old.PlatformOf()}] {
					all = append(all, old)
				}
			}
		}
	}
	sortFiles(all)
	crlf := bytes.Contains(raw, []byte("\r\n"))
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	start := -1
	for i, ln := range lines {
		if ln == "  - name: "+name {
			start = i
		}
	}
	if start < 0 {
		return fmt.Errorf("the registry has no entry %q", name)
	}
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if lines[i] != "" && !strings.HasPrefix(lines[i], "    ") {
			end = i
			break
		}
	}
	// the end of the entry without the blank lines that follow it
	for end > start+1 && lines[end-1] == "" {
		end--
	}
	var block []string
	skipping := false
	for _, ln := range lines[start:end] {
		switch {
		case ln == "    files:":
			skipping = true
		case skipping && strings.HasPrefix(ln, "      "):
		default:
			skipping = false
			block = append(block, ln)
		}
	}
	block = append(block, "    files:")
	block = append(block, strings.Split(strings.TrimSuffix(all.YAML(), "\n"), "\n")...)
	out := append(append(append([]string{}, lines[:start]...), block...), lines[end:]...)
	text := strings.Join(out, "\n")
	// the result must still be a valid registry
	var f extregistry.File
	d := yaml.NewDecoder(strings.NewReader(text))
	d.KnownFields(true)
	if err := d.Decode(&f); err != nil {
		return fmt.Errorf("the changed registry does not parse: %w", err)
	}
	// Only the problems of this entry count here: the other entries of a registry that is being filled one by one may still lack their files; the
	// generator and the tests check the whole file.
	var p []string
	for _, x := range extregistry.Validate(f) {
		if strings.Contains(x, `("`+name+`")`) {
			p = append(p, x)
		}
	}
	if len(p) > 0 {
		return fmt.Errorf("the changed registry is not valid:\n  %s", strings.Join(p, "\n  "))
	}
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return os.WriteFile(registry, []byte(text), 0o644) //nolint:gosec // the registry is a reviewed source file
}
