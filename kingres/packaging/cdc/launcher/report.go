// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The report of the sidecar (change data capture on Kubernetes, ADR 0086; the reader is kingresd's hostfacts/cdcsidecar.go).  The launcher writes it into the shared
// volume, beside the socket, atomically, at its start and every reportEvery: kingresd cannot read the drivers directory or the container's cgroup of the sidecar,
// and a JVM per report would be a start per report.  A report older than two minutes means the sidecar is absent.
const (
	reportSchema = 1
	reportEvery  = 30 * time.Second
)

// Report is the content of report.json.  Fields that are null on the wire are pointers.
type Report struct {
	Schema   int    `json:"schema"`
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
	Runtime  *struct {
		Version string `json:"version"`
		Digest  string `json:"digest"`
	} `json:"runtime"`
	Drivers          []ReportDriver `json:"drivers"`
	MaxRunners       int            `json:"maxRunners"`
	MemoryLimitBytes *int64         `json:"memoryLimitBytes"`
	MemoryFreeBytes  *int64         `json:"memoryFreeBytes"`
	Runners          int            `json:"runners"`
	// RunnerFailures is the number of consecutive failed runs of runners (an end with an error before 60 s; a clean end of another runner leaves it alone, a runner that lived 60 s clears it, and it reads 0 when the last failure is older than 10 minutes); LastRunnerExit and
	// LastRunnerExitAt say how and when the last failed one ended.  They are additive: a reader that does not know them ignores them.
	RunnerFailures   int    `json:"runnerFailures"`
	LastRunnerExit   string `json:"lastRunnerExit,omitempty"`
	LastRunnerExitAt string `json:"lastRunnerExitAt,omitempty"`
	At               string `json:"at"`
}

// ReportDriver is one line of drivers.manifest.
type ReportDriver struct {
	Kind    string `json:"kind"`
	File    string `json:"file"`
	Version string `json:"version"`
	Digest  string `json:"digest"`
}

// places are the files the report is made from; tests replace them.
type places struct {
	root     string // /opt/kingres-cdc
	cgroup   string // /sys/fs/cgroup
	meminfo  string // /proc/meminfo
	cgroupV1 string // /sys/fs/cgroup/memory
	nowFunc  func() time.Time
}

func defaultPlaces() places {
	return places{root: envOr("KINGRES_CDC_ROOT", "/opt/kingres-cdc"), cgroup: "/sys/fs/cgroup", cgroupV1: "/sys/fs/cgroup/memory", meminfo: "/proc/meminfo", nowFunc: time.Now}
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// buildReport reads what the report says; a value that cannot be read is left out (null), never guessed.
func buildReport(p places, maxRunners, runners int) Report {
	r := Report{Schema: reportSchema, Version: version, Protocol: protocol, MaxRunners: maxRunners, Runners: runners, Drivers: []ReportDriver{}}
	if b, err := os.ReadFile(filepath.Join(p.root, "jre", "release")); err == nil {
		sum := sha256.Sum256(b)
		r.Runtime = &struct {
			Version string `json:"version"`
			Digest  string `json:"digest"`
		}{Version: javaVersion(b), Digest: hex.EncodeToString(sum[:])}
	}
	if b, err := os.ReadFile(filepath.Join(p.root, "drivers.manifest")); err == nil {
		r.Drivers = parseManifest(b)
	}
	r.MemoryLimitBytes, r.MemoryFreeBytes = memory(p)
	now := time.Now
	if p.nowFunc != nil {
		now = p.nowFunc
	}
	r.At = now().UTC().Format(time.RFC3339)
	return r
}

func javaVersion(release []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(release))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "JAVA_VERSION="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// parseManifest reads drivers.manifest of kingres-cdc-driver: tab separated kind, file, size, SHA-256, version, time.
func parseManifest(b []byte) []ReportDriver {
	out := []ReportDriver{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 5 || f[0] == "" || f[1] == "" {
			continue
		}
		out = append(out, ReportDriver{Kind: f[0], File: f[1], Digest: f[3], Version: f[4]})
	}
	return out
}

func readInt(path string) (int64, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	s := strings.TrimSpace(string(b))
	if s == "" || s == "max" {
		return 0, false
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// statValue reads one key of a memory.stat file.
func statValue(path, key string) int64 {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && f[0] == key {
			n, _ := strconv.ParseInt(f[1], 10, 64)
			return n
		}
	}
	return 0
}

// memory returns the container's limit and what is free under it: the limit of its cgroup minus its working set (the usage without the inactive page cache,
// as the kubelet counts it).  Without a limit the limit is null and the free memory is MemAvailable.
func memory(p places) (limit, free *int64) {
	var lim, cur, inactive int64
	var ok, okc bool
	if lim, ok = readInt(filepath.Join(p.cgroup, "memory.max")); ok { // cgroup v2
		cur, okc = readInt(filepath.Join(p.cgroup, "memory.current"))
		inactive = statValue(filepath.Join(p.cgroup, "memory.stat"), "inactive_file")
	} else if lim, ok = readInt(filepath.Join(p.cgroupV1, "memory.limit_in_bytes")); ok && lim < 1<<60 { // cgroup v1: an unlimited cgroup reports a huge number
		cur, okc = readInt(filepath.Join(p.cgroupV1, "memory.usage_in_bytes"))
		inactive = statValue(filepath.Join(p.cgroupV1, "memory.stat"), "total_inactive_file")
	} else {
		ok = false
	}
	if ok {
		l := lim
		limit = &l
		if okc {
			f := lim - (cur - inactive)
			if f < 0 {
				f = 0
			}
			free = &f
		}
		return limit, free
	}
	if b, err := os.ReadFile(p.meminfo); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(b))
		for sc.Scan() {
			f := strings.Fields(sc.Text())
			if len(f) >= 2 && f[0] == "MemAvailable:" {
				if kb, err := strconv.ParseInt(f[1], 10, 64); err == nil && kb >= 0 {
					v := kb * 1024
					free = &v
				}
			}
		}
	}
	return nil, free
}

// writeReport writes the report atomically: a temporary file in the same directory, then a rename, mode 0644 (kingresd reads it as a member of the volume's group).
func writeReport(path string, r Report) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".report-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		if werr != nil {
			return werr
		}
		return cerr
	}
	if err := os.Chmod(name, 0o644); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}
