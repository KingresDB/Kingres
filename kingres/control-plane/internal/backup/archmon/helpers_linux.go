// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package archmon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HelperAges returns the age of every running helper process of an instance (a command line with "push --instance <id>"), so that a helper that hangs on a mount
// (design 8.7) can be told from one that is working. The age is the time since the process directory was made, which is the start of the process.
func HelperAges(id int, now time.Time) []time.Duration {
	want := fmt.Sprintf("push\x00--instance\x00%d\x00", id)
	dirs, err := filepath.Glob("/proc/[0-9]*")
	if err != nil {
		return nil
	}
	var out []time.Duration
	for _, d := range dirs {
		b, err := os.ReadFile(filepath.Join(d, "cmdline")) //nolint:gosec // /proc of this host
		if err != nil || !strings.Contains(string(b), want) {
			continue
		}
		fi, err := os.Stat(d)
		if err != nil {
			continue
		}
		out = append(out, now.Sub(fi.ModTime()))
	}
	return out
}
