// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/testdir"
)

// The tests of this file go through the code that writes the state on disk (the marker, the records, the seen keys) and do not prepare that state by hand:
// a test that writes the marker itself cannot find a marker that production code writes in another form (review P4).

// ---- P4: the marker and the running install, through the real writer ----

func TestRunningInstallIsSeenThroughTheRealMarker(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	var duringStatus, duringStatusOther *Response
	var duringInstall *Response
	locksBefore, locksDuring := 0, 0
	taken := 0
	e.cfg.Lock = func(string) (func(), error) { taken++; return func() {}, nil }
	e.h = New(*e.cfg)
	e.run.onInstall = func([]string) {
		// the install is running now: the marker was written by the helper itself
		locksBefore = taken
		ctx, peer := context.Background(), Peer{UID: serviceUID}
		duringStatus = e.h.Handle(ctx, peer, &Request{Op: OpStatus, RequestKey: "task-9-server-c"}, nil)
		duringStatusOther = e.h.Handle(ctx, peer, &Request{Op: OpStatus, RequestKey: "task-8-server-c"}, nil)
		// the same request again: it is told to wait, before it copies anything
		req, fs := e.req(OpInstall, "task-9-server-c", r, debName)
		before := dirEntries(e.cfg.StateDir, "incoming")
		duringInstall = e.h.Handle(ctx, peer, req, fs)
		if after := dirEntries(e.cfg.StateDir, "incoming"); len(after) != len(before) {
			t.Errorf("the replay of a running request copied files: %v then %v", before, after)
		}
		locksDuring = taken
	}
	mustCode(t, e.install(r, "task-9-server-c", debName), CodeOK)
	if duringStatus == nil || duringStatus.State != "running" {
		t.Fatalf("status of the running request: %+v", duringStatus)
	}
	if duringStatusOther.State != "unknown" {
		t.Fatalf("status of another key: %+v", duringStatusOther)
	}
	mustCode(t, duringInstall, CodeBusy)
	if locksDuring != locksBefore {
		t.Fatalf("a question about a request took the lock %d times", locksDuring-locksBefore)
	}
	// the marker has the key, the pid and the start time, in this form
	if _, err := os.Stat(e.h.markerPath()); err == nil {
		t.Fatal("the marker is left after the install")
	}
}

func dirEntries(dir ...string) []string {
	ents, _ := os.ReadDir(filepath.Join(dir...))
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

// The marker as the helper writes it holds the key, the pid and the start time.
func TestMarkerHoldsKeyPidAndStart(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	var marker string
	e.run.onInstall = func([]string) {
		b, err := os.ReadFile(e.h.markerPath())
		if err != nil {
			t.Error(err)
		}
		marker = strings.TrimSpace(string(b))
	}
	mustCode(t, e.install(r, "task-9-server-c", debName), CodeOK)
	if want := fmt.Sprintf("task-9-server-c %d s1", os.Getpid()); marker != want {
		t.Fatalf("marker %q, want %q", marker, want)
	}
}

// An install that died: the helper panics in the middle of the install, so the marker that production code wrote stays. A marker of a process that
// is gone, or whose id another process has now (the start time differs), is not "running".
func TestDiedInstallLeavesTheMarkerThatBlocksEveryKey(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.run.onInstall = func([]string) { panic("the helper died") }
	func() {
		defer func() { _ = recover() }()
		e.install(r, "task-9-server-c", debName)
	}()
	if _, err := os.Stat(e.h.markerPath()); err != nil {
		t.Fatal("no marker after a run that died")
	}
	e.run.onInstall = nil
	installsBefore := e.run.installCalls()
	// the process that wrote it (this one) is "alive" with the same start time: a request for the same key is told to wait
	st := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, RequestKey: "task-9-server-c"}, nil)
	if st.State != "running" {
		t.Fatalf("%+v", st)
	}
	// the id was reused by another process: the start time differs, so the install is not running
	e.cfg.ProcStart = func(int) string { return "s2" }
	e.cfg.Alive = func(pid int, start string) bool { return pid == os.Getpid() && start == "s2" }
	e.h = New(*e.cfg)
	st = e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, RequestKey: "task-9-server-c"}, nil)
	if st.State != "interrupted" {
		t.Fatalf("a reused process id counts as running: %+v", st)
	}
	// no request with any key installs, and the status says why
	mustCode(t, e.install(r, "task-10-server-c", debName), CodeInterrupted)
	mustCode(t, e.install(r, "task-11-server-c", debName), CodeInterrupted)
	if st := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, nil); st.State != "install-interrupted" {
		t.Fatalf("%+v", st)
	}
	if e.run.installCalls() != installsBefore {
		t.Fatal("installed")
	}
	if err := ClearMarker(e.cfg.StateDir); err != nil {
		t.Fatal(err)
	}
	mustCode(t, e.install(r, "task-12-server-c", debName), CodeOK)
}

func TestProcessAliveAndStartOfThisProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the start time is read from /proc")
	}
	start := ProcStart(os.Getpid())
	if start == "" || !ProcessAlive(os.Getpid(), start) {
		t.Fatalf("this process is not alive with its own start time %q", start)
	}
	if ProcessAlive(os.Getpid(), start+"1") {
		t.Fatal("another start time was accepted")
	}
	if ProcessAlive(0x7ffffffe, "") {
		t.Fatal("a process that does not exist is alive")
	}
}

// ---- P1: a replay is no install line ----

func TestReplaysDoNotFloodTheInstallLog(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	mustCode(t, e.install(r, "task-12-server-b", debName), CodeOK)
	if n := strings.Count(e.instLog.String(), "\n"); n != 2 {
		t.Fatalf("install log after the install: %q", e.instLog.String())
	}
	for i := 0; i < 50; i++ {
		mustCode(t, e.install(r, "task-12-server-b", debName), CodeOK)
	}
	if n := strings.Count(e.instLog.String(), "\n"); n != 2 {
		t.Fatalf("a replay wrote to the install log: %d lines", n)
	}
	// the audit log has the install (two lines) and one replay line: the others are counted
	if n := strings.Count(e.audit.String(), "\n"); n != 3 {
		t.Fatalf("audit lines %d: %q", n, e.audit.String())
	}
	e.clock = e.clock.Add(30 * time.Second)
	mustCode(t, e.install(r, "task-12-server-b", debName), CodeOK)
	if !strings.Contains(e.audit.String(), `"suppressed":49`) {
		t.Fatalf("the suppressed replays are not counted: %q", e.audit.String())
	}
}

func TestSuppressedRefusalsAreCounted(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: "nope"}, nil)
	}
	e.clock = e.clock.Add(30 * time.Second)
	e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: "nope"}, nil)
	lines := strings.Split(strings.TrimSpace(e.audit.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[1], `"suppressed":4`) {
		t.Fatalf("%q", lines)
	}
}

// ---- P3: the dependency check on a multiarch host, and a version that looks like an option ----

func TestMultiarchDependency(t *testing.T) {
	cases := []struct {
		name, depends string
		lines         []string
		ok            bool
	}{
		{"the foreign architecture is old and the native one is new", "Depends: libfoo (>= 2.0)\n", []string{"i386 install ok installed 1.0", "amd64 install ok installed 2.5"}, true},
		{"the native one first", "Depends: libfoo (>= 2.0)\n", []string{"amd64 install ok installed 2.5", "i386 install ok installed 1.0"}, true},
		{"only the foreign architecture is new enough", "Depends: libfoo (>= 2.0)\n", []string{"i386 install ok installed 2.5", "amd64 install ok installed 1.0"}, false},
		{"only a foreign architecture is installed", "Depends: libfoo\n", []string{"i386 install ok installed 2.5"}, false},
		{"a foreign architecture does when the dependency says any", "Depends: libfoo:any\n", []string{"i386 install ok installed 2.5"}, true},
		{"a package for all architectures", "Depends: libfoo (>= 2.0)\n", []string{"all install ok installed 2.5"}, true},
		{"the native one is not configured", "Depends: libfoo\n", []string{"amd64 install ok unpacked 2.5", "i386 install ok installed 2.5"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, r := depEnv(t, c.depends)
			e.run.pkgs["libfoo"] = "9"
			e.run.multiarch = map[string][]string{"libfoo": c.lines}
			resp := e.install(r, "task-1-server-b", debName)
			if c.ok {
				mustCode(t, resp, CodeOK)
			} else {
				mustCode(t, resp, CodeDependencies)
			}
		})
	}
}

// A version that starts with a dash is never given to dpkg (it would be read as an option).
func TestVersionLikeAnOptionIsNeverPassedToDpkg(t *testing.T) {
	e, r := depEnv(t, "Depends: libfoo (>= --help)\n")
	e.run.pkgs["libfoo"] = "1.0"
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeDependencies)
	e2, r2 := depEnv(t, "Depends: libfoo (>= 1.0)\n")
	e2.run.pkgs["libfoo"] = "-1"
	mustCode(t, e2.install(r2, "task-1-server-b", debName), CodeDependencies)
	for _, ee := range []*env{e, e2} {
		for _, c := range ee.run.compared {
			for _, a := range c[2:] {
				if strings.HasPrefix(a, "-") && a != c[2] { // c[2] is the relation of dpkg --compare-versions (lt, ge): never an option either
					t.Fatalf("an argument that looks like an option was passed: %q", c)
				}
			}
		}
	}
}

// ---- P2: the budget of the copy phase ----

func TestCopiesThatFailAreBudgeted(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	bad := func(key string) *Response {
		req, _ := e.req(OpInstall, key, r, debName)
		return e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, []*os.File{e.open([]byte("not the package"))})
	}
	for i := 0; i < 3; i++ {
		mustCode(t, bad(fmt.Sprintf("task-%d-server-b", i+1)), CodeHash)
	}
	// the fourth copy is not made, even for a good file
	mustCode(t, e.install(r, "task-4-server-b", debName), CodeBusy)
	if e.run.installCalls() != 0 {
		t.Fatal("installed")
	}
	// after the pause a good copy goes through and clears the count
	e.clock = e.clock.Add(11 * time.Second)
	mustCode(t, e.install(r, "task-5-server-b", debName), CodeOK)
	if s := e.h.readBudget(); s.Fails != 0 {
		t.Fatalf("the count was not cleared: %+v", s)
	}
}

func TestBytesOfFailedCopiesAreBudgeted(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	if err := os.MkdirAll(e.cfg.StateDir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(copyBudgetState{Bytes: budgetHourBytes + 1, WindowStart: e.clock.Unix()})
	if err := os.WriteFile(e.h.budgetPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeBusy)
	e.clock = e.clock.Add(2 * time.Hour)
	mustCode(t, e.install(r, "task-2-server-b", debName), CodeOK)
}

// ---- P10: a file that grows after Stat is cut at the size that was seen ----

func TestFileThatGrowsAfterStatIsCut(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.cfg.Stat = func(f *os.File) (fs.FileInfo, error) { return fakeInfo{size: 5}, nil } // Stat says 5 bytes, the file has more
	e.h = New(*e.cfg)
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeTooLarge)
	if ents := dirEntries(e.cfg.StateDir, "incoming"); len(ents) != 0 {
		t.Fatalf("a copy was left: %v", ents)
	}
}

// ---- P7 and P9: the record of shipped keys is made after the peer check ----

func TestShippedKeysAreRecordedAfterThePeerCheck(t *testing.T) {
	e := newEnv(t)
	seen := e.keys.SeenDir
	e.h.Handle(context.Background(), Peer{UID: 0}, &Request{Op: OpStatus}, nil) // a foreign caller
	if ents := dirEntries(seen); len(ents) != 0 {
		t.Fatalf("a foreign caller made the helper write: %v", ents)
	}
	e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, nil)
	if ents := dirEntries(seen); len(ents) != 1 || ents[0] != fpOf(t, e.signer) {
		t.Fatalf("the shipped key was not recorded: %v", ents)
	}
}

// root may add a key that a package shipped once and dropped; the record is made by the helper (RecordShipped), not by the test.
func TestRootMayAddAKeyThatWasShippedOnce(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	old := putShippedKey(t, ship, 2)
	if err := s.RecordShipped(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(ship, old+".key")); err != nil { // a later package drops the key
		t.Fatal(err)
	}
	if _, err := s.AddEndorsed(vkey(testPriv(2)), endorse(t, testPriv(1), testPriv(2))); err == nil {
		t.Fatal("the socket path added a key that was shipped once")
	}
	if _, err := s.AddLocal(vkey(testPriv(2)), old); err != nil {
		t.Fatalf("root cannot add a key that was shipped once: %v", err)
	}
}

// ---- P5: the object that was checked is the object that is read ----

// A file that is replaced between the check by name and the open is refused (the same file, by its device and inode).
func TestKeyFileReplacedBetweenCheckAndOpenIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.SameFile reads the identity of a path at the time it is asked on Windows; the helper runs on Linux")
	}
	dir := testdir.New(t)
	ship := filepath.Join(dir, "shipped")
	if err := os.MkdirAll(ship, 0o755); err != nil {
		t.Fatal(err)
	}
	fp := putShippedKey(t, ship, 1)
	target := filepath.Join(ship, fp+".key")
	swapped := false
	s := &KeyStore{ShippedDir: ship, AddedDir: filepath.Join(dir, "keys"), CheckOwner: func(fi fs.FileInfo) error {
		if fi.Name() == fp+".key" && !swapped {
			swapped = true // between the check by name and the open the file is replaced by another one
			// the other file is made first, so that it cannot get the identity of the old one, and then it takes the name
			if err := os.WriteFile(target+".new", []byte(vkey(testPriv(1))+"\n"), 0o644); err != nil {
				t.Error(err)
			}
			if err := os.Rename(target+".new", target); err != nil {
				t.Error(err)
			}
		}
		return nil
	}}
	if _, err := s.Load(); err == nil {
		t.Fatal("a file that was replaced after it was checked was read")
	}
}

// A link in a key directory is refused as a key file, and a link in the path of the directory is followed when the directories behind it are good.
func TestKeyFileThatIsALinkIsRefused(t *testing.T) {
	dir := testdir.New(t)
	ship := filepath.Join(dir, "shipped")
	if err := os.MkdirAll(ship, 0o755); err != nil {
		t.Fatal(err)
	}
	fp := putShippedKey(t, ship, 1)
	other := filepath.Join(dir, "elsewhere.key")
	if err := os.Rename(filepath.Join(ship, fp+".key"), other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(ship, fp+".key")); err != nil {
		t.Skip("symbolic links cannot be made here:", err)
	}
	s := &KeyStore{ShippedDir: ship, AddedDir: filepath.Join(dir, "keys"), CheckOwner: func(fs.FileInfo) error { return nil }}
	if _, err := s.Load(); err == nil {
		t.Fatal("a link was read as a key file")
	}
}

// The directory that holds a link in the path is checked too.
func TestDirectoryThatHoldsTheLinkIsChecked(t *testing.T) {
	dir := testdir.New(t)
	holder := filepath.Join(dir, "holder")
	real := filepath.Join(dir, "real", "shipped")
	for _, d := range []string{holder, real} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	putShippedKey(t, real, 1)
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(holder, "link")); err != nil {
		t.Skip("symbolic links cannot be made here:", err)
	}
	s := &KeyStore{ShippedDir: filepath.Join(holder, "link", "shipped"), AddedDir: filepath.Join(dir, "keys"), CheckOwner: func(fi fs.FileInfo) error {
		if fi.Name() == "holder" {
			return fmt.Errorf("a user other than root can write it")
		}
		return nil
	}}
	if _, err := s.Load(); err == nil {
		t.Fatal("the directory that holds the link was not checked")
	}
}

// ---- P8: the markers of retirement are bounded and do not count against the key directory ----

func TestManyMarkersDoNotMakeTheDirectoryUnreadable(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	putShippedKey(t, ship, 3)
	if err := os.MkdirAll(s.AddedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		name := fmt.Sprintf("%064x.retired", i+1000)
		if err := os.WriteFile(filepath.Join(s.AddedDir, name), []byte("retired: 2026-12-01\nby: statement\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Trusted(); err != nil {
		t.Fatalf("300 markers made the key directory unreadable: %v", err)
	}
}

func TestRetirementsOfUnknownKeysAreBounded(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	putShippedKey(t, ship, 3)
	n := 0
	for i := 0; i < maxUnknownMarkers+5; i++ {
		fp := fmt.Sprintf("%064x", i+1)
		if err := s.RetireSigned(fp, retirement(t, testPriv(3), fp)); err == nil {
			n++
		}
	}
	if n != maxUnknownMarkers {
		t.Fatalf("%d retirements of unknown keys were kept, want %d", n, maxUnknownMarkers)
	}
	if _, err := s.Trusted(); err != nil {
		t.Fatal(err)
	}
}

func TestTooManyStraysStillRefuseTheDirectory(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	for i := 0; i <= maxKeyEntries; i++ {
		if err := os.WriteFile(filepath.Join(ship, fmt.Sprintf("stray-%d", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Load(); err == nil {
		t.Fatal("a directory of 257 other files was read")
	}
}

// ---- the fourth read: Q2, Q3, Q4, Q7 ----

// Q3: a qualifier other than :any is refused, not ignored.
func TestOtherArchitectureQualifierIsRefused(t *testing.T) {
	e, r := depEnv(t, "Depends: libfoo:i386\n")
	e.run.pkgs["libfoo"] = "1.0"
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeDependencies)
}

// Q4: the marker belongs to one request; a record of another key that says "running" is not running because an install of this key is.
func TestRunningMarkerBelongsToItsKey(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	if err := e.h.writeRecord(Record{Key: "task-7-server-c", File: debName, SHA256: "x", State: "running", Started: "2026-12-01T09:00:00Z"}); err != nil { // a record of a run that died
		t.Fatal(err)
	}
	var mine, other *Response
	e.run.onInstall = func([]string) {
		ctx, peer := context.Background(), Peer{UID: serviceUID}
		mine = e.h.Handle(ctx, peer, &Request{Op: OpStatus, RequestKey: "task-9-server-c"}, nil)
		other = e.h.Handle(ctx, peer, &Request{Op: OpStatus, RequestKey: "task-7-server-c"}, nil)
	}
	mustCode(t, e.install(r, "task-9-server-c", debName), CodeOK)
	if mine.State != "running" || other.State != "interrupted" {
		t.Fatalf("mine %q, other %q", mine.State, other.State)
	}
}

// Q4: a marker without a start time is taken as stale: the process id alone proves nothing.
func TestMarkerWithoutStartTimeIsStale(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.cfg.ProcStart = func(int) string { return "" } // /proc could not be read
	e.h = New(*e.cfg)
	var st *Response
	e.run.onInstall = func([]string) {
		st = e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, RequestKey: "task-9-server-c"}, nil)
	}
	mustCode(t, e.install(r, "task-9-server-c", debName), CodeOK)
	if st.State == "running" {
		t.Fatalf("a marker without a start time counts as running: %+v", st)
	}
}

// Q2: a full disk found while copying is not the peer's doing and does not count against it; the stall of a copy is cut sooner.
func TestFullDiskDoesNotCountAgainstThePeer(t *testing.T) {
	e := newEnv(t)
	e.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	r := e.goodRelease()
	for i := 0; i < 5; i++ {
		calls := 0
		e.freeFn = func() uint64 {
			calls++
			if calls >= 3 {
				return 1 << 20
			}
			return 1 << 40
		}
		mustCode(t, e.install(r, fmt.Sprintf("task-%d-server-b", i+1), debName, plpythonName), CodeSpace)
	}
	if s := e.h.readBudget(); s.Fails != 0 || s.Bytes != 0 {
		t.Fatalf("a full disk was counted: %+v", s)
	}
	e.freeFn = func() uint64 { return 1 << 40 }
	mustCode(t, e.install(r, "task-9-server-b", debName, plpythonName), CodeOK)
}

func TestDefaultCopyDeadlineIsBounded(t *testing.T) {
	h := New(Config{})
	if d := h.c.CopyTimeout(4 << 30); d < 5*time.Minute || d > 15*time.Minute {
		t.Fatalf("the deadline of a copy of 4 GiB is %v", d)
	}
	if d := h.c.CopyTimeout(1); d < 20*time.Second || d > time.Minute {
		t.Fatalf("the floor of the deadline is %v", d)
	}
}

// Q7: the error of a write to a log goes to the journal, it is not dropped.
func TestLogWriteErrorIsReported(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	var errs []error
	e.cfg.InstallAudit = failingWriter{}
	e.cfg.Audit = failingWriter{}
	e.cfg.LogError = func(err error) { errs = append(errs, err) }
	e.h = New(*e.cfg)
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeOK)
	if len(errs) < 3 { // the start line and the end line to both logs, at least
		t.Fatalf("%d write errors were reported", len(errs))
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, fmt.Errorf("no space left on device") }
