// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReportFromFiles(t *testing.T) {
	d := t.TempDir()
	root, cg := filepath.Join(d, "root"), filepath.Join(d, "cg")
	rel := "JAVA_VERSION=\"21.0.13.1\"\nIMPLEMENTOR=\"Eclipse Adoptium\"\n"
	put(t, root, "jre/release", rel)
	put(t, root, "drivers.manifest", "oracle\tojdbc11.jar\t7000000\tabc123\t23.5.0.24.07\t2026-12-22T10:00:00Z\nbroken line\n")
	put(t, cg, "memory.max", "2281701376\n")
	put(t, cg, "memory.current", "1000000000\n")
	put(t, cg, "memory.stat", "anon 1\ninactive_file 200000000\n")
	version = "0.6.0"
	r := buildReport(places{root: root, cgroup: cg, cgroupV1: filepath.Join(d, "none"), meminfo: filepath.Join(d, "none"), nowFunc: func() time.Time { return time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC) }}, 2, 1)
	sum := sha256.Sum256([]byte(rel))
	if r.Runtime == nil || r.Runtime.Version != "21.0.13.1" || r.Runtime.Digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("runtime %+v", r.Runtime)
	}
	if len(r.Drivers) != 1 || r.Drivers[0] != (ReportDriver{Kind: "oracle", File: "ojdbc11.jar", Version: "23.5.0.24.07", Digest: "abc123"}) {
		t.Fatalf("drivers %+v", r.Drivers)
	}
	if r.MemoryLimitBytes == nil || *r.MemoryLimitBytes != 2281701376 {
		t.Fatalf("limit %v", r.MemoryLimitBytes)
	}
	if r.MemoryFreeBytes == nil || *r.MemoryFreeBytes != 2281701376-(1000000000-200000000) {
		t.Fatalf("free %v", r.MemoryFreeBytes)
	}
	if r.MaxRunners != 2 || r.Runners != 1 || r.Version != "0.6.0" || r.Protocol != 1 || r.Schema != 1 || r.At != "2026-12-22T10:00:00Z" {
		t.Fatalf("report %+v", r)
	}
	b, _ := json.Marshal(r)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"schema", "version", "protocol", "runtime", "drivers", "maxRunners", "memoryLimitBytes", "memoryFreeBytes", "runners", "at"} {
		if _, ok := m[k]; !ok {
			t.Errorf("key %s missing", k)
		}
	}
}

func TestReportWithoutLimitUsesMemAvailable(t *testing.T) {
	d := t.TempDir()
	cg := filepath.Join(d, "cg")
	put(t, cg, "memory.max", "max\n")
	put(t, d, "meminfo", "MemTotal: 100 kB\nMemAvailable:    2048 kB\n")
	r := buildReport(places{root: filepath.Join(d, "none"), cgroup: cg, cgroupV1: filepath.Join(d, "none"), meminfo: filepath.Join(d, "meminfo")}, 2, 0)
	if r.MemoryLimitBytes != nil {
		t.Errorf("limit %v, want null", *r.MemoryLimitBytes)
	}
	if r.MemoryFreeBytes == nil || *r.MemoryFreeBytes != 2048*1024 {
		t.Errorf("free %v", r.MemoryFreeBytes)
	}
	if r.Runtime != nil || len(r.Drivers) != 0 {
		t.Errorf("a missing runtime must be null and no drivers, got %+v %+v", r.Runtime, r.Drivers)
	}
	b, _ := json.Marshal(r)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["runtime"] != nil || m["memoryLimitBytes"] != nil {
		t.Errorf("null expected: %v", m)
	}
	if _, ok := m["drivers"].([]any); !ok {
		t.Errorf("drivers must be [] not null: %v", m["drivers"])
	}
}

func TestWriteReportIsAtomicAndReadable(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "report.json")
	for i := 0; i < 3; i++ {
		if err := writeReport(p, Report{Schema: 1, MaxRunners: i}); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode %v err %v", fi, err)
	}
	if m, _ := filepath.Glob(filepath.Join(d, ".report-*")); len(m) != 0 {
		t.Fatalf("temporary files stayed: %v", m)
	}
	b, _ := os.ReadFile(p)
	var r Report
	if err := json.Unmarshal(b, &r); err != nil || r.MaxRunners != 2 {
		t.Fatalf("%v %+v", err, r)
	}
}
