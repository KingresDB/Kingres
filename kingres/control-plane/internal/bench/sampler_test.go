// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package bench

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const meminfoFixture = `MemTotal:       16384000 kB
MemFree:         1000000 kB
MemAvailable:    8388608 kB
Buffers:          100000 kB
`

// A real stat line has the command in parentheses and may hold spaces and
// parentheses; field 22 is the start time.
func statLine(pid int, comm string, start int64) string {
	return strings.Join([]string{itoa(pid), "(" + comm + ")", "S", "1", "1", "1", "0", "-1", "4194560", "100", "0", "0", "0",
		"5", "6", "0", "0", "20", "0", "1", "0", itoa64(start), "123456", "789"}, " ")
}

func itoa(i int) string     { return strconv.Itoa(i) }
func itoa64(i int64) string { return strconv.FormatInt(i, 10) }
func fmtInt(i int64) string { return strconv.FormatInt(i, 10) }

func TestParseMemAvailable(t *testing.T) {
	v, err := ParseMemAvailable(meminfoFixture)
	if err != nil || v != 8388608*1024 {
		t.Errorf("%d %v", v, err)
	}
	if _, err := ParseMemAvailable("MemTotal: 1 kB\n"); err == nil {
		t.Errorf("no MemAvailable")
	}
	if _, err := ParseMemAvailable("MemAvailable: lots kB\n"); err == nil {
		t.Errorf("garbage")
	}
}

func TestParseStat(t *testing.T) {
	name, st, err := ParseStat(statLine(42, "postgres", 987654))
	if err != nil || name != "postgres" || st != 987654 {
		t.Errorf("%q %d %v", name, st, err)
	}
	name, st, err = ParseStat(statLine(43, "my (odd) proc", 55))
	if err != nil || name != "my (odd) proc" || st != 55 {
		t.Errorf("name with parentheses: %q %d %v", name, st, err)
	}
	for _, bad := range []string{"", "1 postgres S 1", "1 (x) S 1 2"} {
		if _, _, err := ParseStat(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseVmRSSAndIO(t *testing.T) {
	if v := ParseVmRSS("Name:\tx\nVmRSS:\t  2048 kB\nThreads: 1\n"); v != 2048*1024 {
		t.Errorf("%d", v)
	}
	if v := ParseVmRSS("Name:\tkthreadd\n"); v != 0 {
		t.Errorf("kernel thread: %d", v)
	}
	if v := ParseWriteBytes("rchar: 1\nwchar: 2\nwrite_bytes: 4096\ncancelled_write_bytes: 0\n"); v != 4096 {
		t.Errorf("%d", v)
	}
	if v := ParseWriteBytes(""); v != 0 {
		t.Errorf("%d", v)
	}
}

func writeProc(t *testing.T, root string, pid int, comm string, start, rssKB, wbytes int64) {
	t.Helper()
	d := filepath.Join(root, itoa(pid))
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(n, s string) {
		if err := os.WriteFile(filepath.Join(d, n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("stat", statLine(pid, comm, start))
	put("status", "Name:\t"+comm+"\nVmRSS:\t"+fmtInt(rssKB)+" kB\n")
	put("io", "write_bytes: "+fmtInt(wbytes)+"\n")
}

func fixtureProc(t *testing.T) string {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "meminfo"), []byte(meminfoFixture), 0o644); err != nil {
		t.Fatal(err)
	}
	writeProc(t, root, 100, "postgres", 5000, 300*1024, 10*1024*1024)
	writeProc(t, root, 101, "kingresd", 5001, 3*1024*1024, 0) // 3 GiB resident
	writeProc(t, root, 200, "firefox", 7000, 4*1024*1024, 0)  // not owned
	if err := os.WriteFile(filepath.Join(root, "version"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "self"), 0o755); err != nil { // not numeric
		t.Fatal(err)
	}
	return root
}

func fakeStatfs(m map[string][2]int64) func(string) (int64, int64, error) {
	return func(p string) (int64, int64, error) {
		v, ok := m[p]
		if !ok {
			return 0, 0, errors.New("no such path " + p)
		}
		return v[0], v[1], nil
	}
}

func TestProcSamplerOnFixtures(t *testing.T) {
	root := fixtureProc(t)
	hist := filepath.Join(t.TempDir(), "history.jsonl")
	if err := os.WriteFile(hist, make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	coll := t.TempDir()
	if err := os.WriteFile(filepath.Join(coll, "a"), make([]byte, 300), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(coll, "b"), make([]byte, 200), 0o644); err != nil {
		t.Fatal(err)
	}
	o := NewOwned()
	o.Register(100, 5000)
	o.Register(101, 5001)
	s := &ProcSampler{ProcRoot: root, BudgetPath: "/b", RootPath: "/", TmpPath: "/tmp", CPath: "/mnt/c",
		HistoryFile: hist, CollectorDir: coll, Owned: o,
		Statfs: fakeStatfs(map[string][2]int64{"/b": {3 * GiB, 4 * GiB}, "/": {80 * GiB, 200 * GiB}, "/tmp": {80 * GiB, 200 * GiB}, "/mnt/c": {100 * GiB, 500 * GiB}})}
	got, err := s.Sample()
	if err != nil {
		t.Fatal(err)
	}
	if got.BudgetTotal != 4*GiB || got.BudgetUsed != 1*GiB || got.RootFree != 80*GiB || got.CFree != 100*GiB ||
		got.MemAvailable != 8*GiB || got.HistoryBytes != 1000 || got.CollectorBytes != 500 {
		t.Errorf("%+v", got)
	}
	procs, err := s.Processes()
	if err != nil {
		t.Fatal(err)
	}
	if len(procs) != 2 {
		t.Fatalf("only the two owned processes are counted: %+v", procs)
	}
	// The 3 GiB kingresd is over the 2 GiB rule; the watcher judges that.
	if d := JudgeProcesses(procs); d.Status != "process_memory" {
		t.Errorf("%+v", d)
	}
	// A reused pid (another start time) is not counted.
	o.Register(100, 1)
	procs, _ = s.Processes()
	if len(procs) != 1 || procs[0].PID != 101 {
		t.Errorf("reused pid counted: %+v", procs)
	}
}

func TestProcSamplerErrorsStopTheRun(t *testing.T) {
	root := fixtureProc(t)
	s := &ProcSampler{ProcRoot: root, BudgetPath: "/b", RootPath: "/", TmpPath: "/tmp",
		Statfs: fakeStatfs(map[string][2]int64{"/b": {1, 2}, "/": {1, 2}})}
	if _, err := s.Sample(); err == nil {
		t.Errorf("missing /tmp statfs must be an error")
	}
	s.Statfs = fakeStatfs(map[string][2]int64{"/b": {1, 2}, "/": {1, 2}, "/tmp": {1, 2}})
	s.ProcRoot = t.TempDir() // no meminfo
	if _, err := s.Sample(); err == nil {
		t.Errorf("missing meminfo must be an error")
	}
	w := &Watcher{Sampler: s, Start: Sample{}}
	if d := w.step(); d.Status != "watcher_blind" {
		t.Errorf("a watcher that cannot see stops the run: %+v", d)
	}
}

func TestCPathEmptyIsNotWatched(t *testing.T) {
	root := fixtureProc(t)
	s := &ProcSampler{ProcRoot: root, BudgetPath: "/b", RootPath: "/", TmpPath: "/tmp",
		Statfs: fakeStatfs(map[string][2]int64{"/b": {3 * GiB, 4 * GiB}, "/": {100 * GiB, 200 * GiB}, "/tmp": {GiB, 2 * GiB}})}
	got, err := s.Sample()
	if err != nil {
		t.Fatal(err)
	}
	if d := Judge(got, got); d.Action != Continue {
		t.Errorf("%+v", d)
	}
}

func TestParseCorePattern(t *testing.T) {
	if ParseCorePattern("|/usr/lib/wsl/capture-crash %p\n") != "|/usr/lib/wsl/capture-crash %p" {
		t.Errorf("trim")
	}
}
