// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// An instance runs the logging collector (logging_collector = on), which takes over the messages of the postmaster once it
// has started to redirect them. A failure to bind the port comes after that, so it is in a file of the log directory and
// not in kingres-startup.log, which only says "redirecting log output to logging collector process". The functions
// below let a failed start look in both places.

const (
	// logDirFiles is how many of the files that changed during a start are read, the newest first.
	logDirFiles = 3
	// logDirRead is how much of the end of such a file is read.
	logDirRead = 64 << 10
)

// logDirSizes returns the size of every regular file of the log directory (nil when it cannot be read): what the files
// held before a start.
func logDirSizes(dir string) map[string]int64 {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	sizes := make(map[string]int64, len(ents))
	for _, e := range ents {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			sizes[e.Name()] = info.Size()
		}
	}
	return sizes
}

// logDirSince returns what the files of the log directory got after the sizes in before were taken: for each of the newest
// logDirFiles files that are new or longer, the end of the new part (at most logDirRead bytes); a file that is shorter than
// before (it was truncated on rotation) is read from its start. The parts are joined with a newline.
func logDirSince(dir string, before map[string]int64) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	type changed struct {
		name string
		size int64
		mod  int64
	}
	var files []changed
	for _, e := range ents {
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if old, ok := before[e.Name()]; ok && old == info.Size() {
			continue
		}
		files = append(files, changed{e.Name(), info.Size(), info.ModTime().UnixNano()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod > files[j].mod })
	if len(files) > logDirFiles {
		files = files[:logDirFiles]
	}
	var parts []string
	for _, f := range files {
		from := before[f.name]
		if from > f.size {
			from = 0
		}
		if f.size-from > logDirRead {
			from = f.size - logDirRead
		}
		fh, err := os.Open(filepath.Join(dir, f.name)) //nolint:gosec // a file of the log directory of the instance
		if err != nil {
			continue
		}
		b := make([]byte, f.size-from)
		n, _ := fh.ReadAt(b, from)
		_ = fh.Close()
		parts = append(parts, string(b[:n]))
	}
	return strings.Join(parts, "\n")
}

// foldTail is the end (at most 2 KiB) of text with the newlines folded to " | ", as the startup log is shown in an error.
func foldTail(text string) string {
	if len(text) > 2048 {
		text = text[len(text)-2048:]
	}
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " | ")), " ")
}
