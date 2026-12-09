// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ProcSampler is the real Sampler: it reads /proc and calls statfs. Every
// input is injectable, so it is tested on fixture files and a fake statfs.
type ProcSampler struct {
	// ProcRoot is /proc (a fixture directory in tests).
	ProcRoot string
	// Statfs returns the free and total bytes of the file system holding path.
	Statfs func(path string) (free, total int64, err error)
	// Paths: the budget file system, the root file system, /tmp and C: (as
	// seen through /mnt/c). An empty C path means C: is not watched.
	BudgetPath, RootPath, TmpPath, CPath string
	// BlockWritten returns the bytes written to the block device of the file
	// system holding path and the device's identity (RealBlockWritten). Nil
	// or failing means the writes into the budget file system are not known.
	BlockWritten func(path string) (written int64, identity uint64, err error)
	// HistoryFile and CollectorDir are measured for their caps.
	HistoryFile  string
	CollectorDir string
	// Owned is the registry of processes of the run; only they are counted.
	Owned *Owned
}

// Sample reads the machine once.
func (s *ProcSampler) Sample() (Sample, error) {
	var out Sample
	free, total, err := s.Statfs(s.BudgetPath)
	if err != nil {
		return out, fmt.Errorf("statfs of the budget file system: %w", err)
	}
	out.BudgetTotal, out.BudgetUsed = total, total-free
	if s.BlockWritten != nil {
		if w, id, berr := s.BlockWritten(s.BudgetPath); berr == nil {
			out.BudgetDevKnown, out.BudgetDevWritten, out.BudgetDevIdentity = true, w, id
		}
	}
	if out.RootFree, _, err = s.Statfs(s.RootPath); err != nil {
		return out, fmt.Errorf("statfs of /: %w", err)
	}
	if out.TmpFree, _, err = s.Statfs(s.TmpPath); err != nil {
		return out, fmt.Errorf("statfs of /tmp: %w", err)
	}
	if s.CPath != "" {
		if out.CFree, _, err = s.Statfs(s.CPath); err != nil {
			return out, fmt.Errorf("statfs of C: %w", err)
		}
	} else {
		// Not watched: report a value that no line reacts to.
		out.CFree = 1 << 50
	}
	b, err := os.ReadFile(filepath.Join(s.ProcRoot, "meminfo"))
	if err != nil {
		return out, err
	}
	if out.MemAvailable, err = ParseMemAvailable(string(b)); err != nil {
		return out, err
	}
	if s.HistoryFile != "" {
		if fi, err := os.Stat(s.HistoryFile); err == nil {
			out.HistoryBytes = fi.Size()
		}
	}
	if s.CollectorDir != "" {
		out.CollectorBytes = dirSize(s.CollectorDir)
	}
	return out, nil
}

func dirSize(dir string) int64 {
	var n int64
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && !e.IsDir() {
			n += fi.Size()
		}
	}
	return n
}

// Processes reads the processes of the run: the entries of /proc whose id and
// start time are in the registry.
func (s *ProcSampler) Processes() ([]ProcInfo, error) {
	entries, err := os.ReadDir(s.ProcRoot)
	if err != nil {
		return nil, err
	}
	var out []ProcInfo
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		p, err := ReadProc(s.ProcRoot, pid)
		if err != nil {
			continue // the process ended while we looked
		}
		if s.Owned != nil && s.Owned.MaySignal(p) != nil {
			// Not owned (or a never-signalled name): not counted as a
			// process of the run.
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

// ReadProc reads one process from a /proc tree.
func ReadProc(procRoot string, pid int) (ProcInfo, error) {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return ProcInfo{}, err
	}
	name, start, err := ParseStat(string(stat))
	if err != nil {
		return ProcInfo{}, fmt.Errorf("pid %d: %w", pid, err)
	}
	p := ProcInfo{PID: pid, Name: name, StartTime: start}
	if b, err := os.ReadFile(filepath.Join(dir, "status")); err == nil {
		p.RSSBytes = ParseVmRSS(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "io")); err == nil {
		p.WriteBytes = ParseWriteBytes(string(b))
		p.CancelledBytes = ParseCancelledWriteBytes(string(b))
	}
	return p, nil
}

// ParseMemAvailable returns MemAvailable of /proc/meminfo in bytes.
func ParseMemAvailable(meminfo string) (int64, error) {
	sc := bufio.NewScanner(strings.NewReader(meminfo))
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemAvailable:"); ok {
			f := strings.Fields(rest)
			if len(f) < 1 {
				break
			}
			kb, err := strconv.ParseInt(f[0], 10, 64)
			if err != nil {
				return 0, fmt.Errorf("meminfo: %w", err)
			}
			return kb * 1024, nil
		}
	}
	return 0, fmt.Errorf("meminfo has no MemAvailable")
}

// ParseStat returns the command name and the start time of /proc/<pid>/stat.
// The name is in parentheses and may hold spaces and parentheses, so the fields
// are counted after the last closing parenthesis; the start time is field 22
// of the line, which is the 20th field after the name.
func ParseStat(stat string) (name string, startTicks int64, err error) {
	open := strings.IndexByte(stat, '(')
	closeP := strings.LastIndexByte(stat, ')')
	if open < 0 || closeP < open {
		return "", 0, fmt.Errorf("stat has no command name")
	}
	name = stat[open+1 : closeP]
	f := strings.Fields(stat[closeP+1:])
	// f[0] is field 3 (state); field 22 is f[19].
	if len(f) < 20 {
		return "", 0, fmt.Errorf("stat has %d fields after the name, need 20", len(f))
	}
	startTicks, err = strconv.ParseInt(f[19], 10, 64)
	if err != nil {
		return "", 0, fmt.Errorf("stat start time: %w", err)
	}
	return name, startTicks, nil
}

// ParseVmRSS returns the resident size of /proc/<pid>/status in bytes, or 0
// for a kernel thread that has none.
func ParseVmRSS(status string) int64 {
	for _, l := range strings.Split(status, "\n") {
		if rest, ok := strings.CutPrefix(l, "VmRSS:"); ok {
			f := strings.Fields(rest)
			if len(f) >= 1 {
				if kb, err := strconv.ParseInt(f[0], 10, 64); err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

// ParseWriteBytes returns write_bytes of /proc/<pid>/io, the bytes the process
// caused to be sent to the storage layer.
func ParseWriteBytes(io string) int64 {
	for _, l := range strings.Split(io, "\n") {
		if rest, ok := strings.CutPrefix(l, "write_bytes:"); ok {
			if v, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil {
				return v
			}
		}
	}
	return 0
}

// ParseCorePattern trims /proc/sys/kernel/core_pattern.
func ParseCorePattern(s string) string { return strings.TrimSpace(s) }

// ParseBlockStatWritten returns the bytes written of /sys/dev/block/M:N/stat:
// the seventh field is the number of sectors written, of 512 bytes each.
func ParseBlockStatWritten(stat string) (int64, error) {
	f := strings.Fields(stat)
	if len(f) < 7 {
		return 0, fmt.Errorf("block stat has %d fields, need 7", len(f))
	}
	n, err := strconv.ParseInt(f[6], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("block stat sectors written: %w", err)
	}
	return n * 512, nil
}

// ParseCancelledWriteBytes returns cancelled_write_bytes of /proc/<pid>/io:
// what the process counted in write_bytes but that was never written because
// the file was deleted or truncated first (WAL segments that are recycled, temporary files).
func ParseCancelledWriteBytes(io string) int64 {
	for _, l := range strings.Split(io, "\n") {
		if rest, ok := strings.CutPrefix(l, "cancelled_write_bytes:"); ok {
			if v, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64); err == nil {
				return v
			}
		}
	}
	return 0
}
