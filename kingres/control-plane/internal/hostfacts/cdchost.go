// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package hostfacts

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

// The places of the package of change data capture (phase 25, design sections 13 and 17).
const (
	// DefaultCdcRoot is the tree of the package (the bundled runtime, the jars, the drivers and their manifest).
	DefaultCdcRoot = "/opt/kingres-cdc"
	// DefaultCdcSocket is the socket that the socket unit (or the launcher of the image) listens on.
	DefaultCdcSocket = "/run/kingres-cdc/runner.sock"
	defaultMeminfo   = "/proc/meminfo"
)

// CdcHost is this server's report of what it can run for change data capture, the answer of the internal call POST /host/cdc (design section 17): the version of the
// package, the bundled runtime (its version and the digest of its release file, so that a missing or changed tree is seen), the manifest of the drivers, the socket and the free
// memory. Every value that cannot be read is nil (never "none"); the runners are the caller's to fill. No secret is read. CdcRoot, CdcSocket and Meminfo of the Reader replace the
// default places (tests).
func (r Reader) CdcHost() api.CdcServer {
	root := r.CdcRoot
	if root == "" {
		root = DefaultCdcRoot
	}
	out := api.CdcServer{Runners: []int64{}}
	for _, p := range r.Packages() {
		if p.Name == api.PackageCDC {
			v := p.Version
			out.PackageVersion = &v
		}
	}
	if b, err := readSmall(filepath.Join(root, "jre", "release")); err == nil {
		sum := sha256.Sum256(b)
		out.Runtime = &struct {
			Version string `json:"version"`
			Digest  string `json:"digest"`
		}{Version: javaVersion(b), Digest: hex.EncodeToString(sum[:])}
	}
	if b, err := readSmall(filepath.Join(root, "drivers.manifest")); err == nil {
		out.Drivers = parseDriverManifest(b)
	}
	sock := r.CdcSocket
	if sock == "" {
		sock = DefaultCdcSocket
	}
	if fi, err := os.Stat(sock); err == nil && fi.Mode()&os.ModeSocket != 0 {
		out.Socket = &sock
	}
	mem := r.Meminfo
	if mem == "" {
		mem = defaultMeminfo
	}
	if b, err := readSmall(mem); err == nil {
		out.FreeMemoryBytes = memAvailable(b)
	}
	return out
}

// javaVersion reads JAVA_VERSION="..." of the release file of the runtime ("" when absent).
func javaVersion(release []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(release))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "JAVA_VERSION="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// parseDriverManifest reads drivers.manifest of kingres-cdc-driver: one line per driver, tab separated: kind, file, size, SHA-256, version (more columns are ignored).
func parseDriverManifest(b []byte) []struct {
	Kind    string `json:"kind"`
	File    string `json:"file"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
} {
	out := []struct {
		Kind    string `json:"kind"`
		File    string `json:"file"`
		Version string `json:"version"`
		Digest  string `json:"digest"`
	}{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 5 || f[0] == "" || f[1] == "" {
			continue
		}
		out = append(out, struct {
			Kind    string `json:"kind"`
			File    string `json:"file"`
			Version string `json:"version"`
			Digest  string `json:"digest"`
		}{Kind: f[0], File: f[1], Digest: f[3], Version: f[4]})
	}
	return out
}

// memAvailable reads MemAvailable of /proc/meminfo in bytes (nil when absent).
func memAvailable(b []byte) *int64 {
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 && f[0] == "MemAvailable:" {
			kb, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil || kb < 0 {
				return nil
			}
			v := kb * 1024
			return &v
		}
	}
	return nil
}
