// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package serverinfo

import (
	"os"
	"path/filepath"
	"testing"
)

const host = int64(64) << 30

func put(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryLimit(t *testing.T) {
	cases := []struct {
		name   string
		proc   string
		files  map[string]string
		want   int64
		wantOK bool
	}{
		{"v2 container limit", "0::/kubepods/pod1/ctr\n", map[string]string{"kubepods/pod1/ctr/memory.max": "8589934592\n"}, 8 << 30, true},
		{"v2 pod limit only", "0::/kubepods/pod1/ctr\n", map[string]string{"kubepods/pod1/ctr/memory.max": "max\n", "kubepods/pod1/memory.max": "4294967296\n"}, 4 << 30, true},
		{"v2 smallest of the chain", "0::/a/b\n", map[string]string{"a/b/memory.max": "8589934592", "a/memory.max": "2147483648", "memory.max": "max"}, 2 << 30, true},
		{"v2 no limit", "0::/a\n", map[string]string{"a/memory.max": "max"}, 0, false},
		{"v2 limit above the machine is no limit", "0::/a\n", map[string]string{"a/memory.max": "137438953472"}, 0, false},
		{"v2 garbage", "0::/a\n", map[string]string{"a/memory.max": "lots"}, 0, false},
		{"v2 zero", "0::/a\n", map[string]string{"a/memory.max": "0"}, 0, false},
		{"v1 limit", "4:memory:/docker/x\n3:cpu:/docker/x\n", map[string]string{"memory/docker/x/memory.limit_in_bytes": "1073741824"}, 1 << 30, true},
		{"v1 unlimited sentinel", "4:memory:/docker/x\n", map[string]string{"memory/docker/x/memory.limit_in_bytes": "9223372036854771712"}, 0, false},
		{"v1 nested", "4:memory:/a/b\n", map[string]string{"memory/a/b/memory.limit_in_bytes": "9223372036854771712", "memory/a/memory.limit_in_bytes": "3221225472"}, 3 << 30, true},
		{"no files", "0::/a\n", nil, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			put(t, root, "proc-cgroup", c.proc)
			for k, v := range c.files {
				put(t, root, k, v)
			}
			got, ok := memoryLimitAt(filepath.Join(root, "proc-cgroup"), root, host)
			if ok != c.wantOK || got != c.want {
				t.Errorf("got %d, %v; want %d, %v", got, ok, c.want, c.wantOK)
			}
		})
	}
	if _, ok := memoryLimitAt(filepath.Join(t.TempDir(), "missing"), t.TempDir(), host); ok {
		t.Error("a missing /proc/self/cgroup gives a limit")
	}
}

func TestMemoryUsed(t *testing.T) {
	root := t.TempDir()
	put(t, root, "proc-cgroup", "0::/a/b\n")
	put(t, root, "a/b/memory.current", "1000\n")
	put(t, root, "a/b/memory.stat", "anon 600\ninactive_file 300\n")
	if got, ok := memoryUsedAt(filepath.Join(root, "proc-cgroup"), root); !ok || got != 700 {
		t.Errorf("got %d, %v; want 700 (current minus the inactive file cache)", got, ok)
	}
	put(t, root, "proc-cgroup", "4:memory:/a\n")
	if _, ok := memoryUsedAt(filepath.Join(root, "proc-cgroup"), root); ok {
		t.Error("cgroup v1 reports a use that was not measured")
	}
}
