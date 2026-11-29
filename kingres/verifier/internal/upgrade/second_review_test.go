// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"context"
	"fmt"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/testdir"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ---- N2: the audit log ----

func TestAuditLineHoldsNoSecretsAndEveryRefusalIsLimited(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	ctx := context.Background()
	req := &Request{Op: "run\n{\"code\":\"ok\"}", RequestKey: "x\ny", Files: []string{"a\nb"}}
	e.h.Handle(ctx, Peer{UID: serviceUID}, req, nil)
	e.h.Handle(ctx, Peer{UID: serviceUID}, req, nil) // the same code again: no line
	e.h.Handle(ctx, Peer{UID: 0}, req, nil)          // a foreign caller: a line of its own
	e.h.Handle(ctx, Peer{UID: 0}, req, nil)          // again: none
	e.h.Handle(ctx, Peer{UID: 5}, req, nil)          // another foreign uid: a line
	// a flood of refusals of one kind is one line
	for i := 0; i < 50; i++ {
		e.h.Handle(ctx, Peer{UID: serviceUID}, &Request{Op: OpInstall, RequestKey: "task-flood-1", Files: []string{"kingres_0.2.2+pg18-1_amd64.deb"}, Sums: r.sums, Note: r.note}, []*os.File{e.open([]byte("x"))})
	}
	e.install(r, "task-1-server-b", debName)
	for _, l := range strings.Split(strings.TrimSpace(e.audit.String()), "\n") {
		if !strings.HasPrefix(l, "{") || !strings.HasSuffix(l, "}") || strings.Contains(l, vkey(e.signer)) {
			t.Fatalf("bad audit line %q", l)
		}
	}
	// E_REQUEST, E_PEER (uid 0), E_PEER (uid 5), E_NOT_LISTED, and the start and the end of the install
	if n := strings.Count(e.audit.String(), "\n"); n != 6 {
		t.Fatalf("%d audit lines: %q", n, e.audit.String())
	}
	// the install log holds the install's two lines and nothing else
	if n := strings.Count(e.instLog.String(), "\n"); n != 2 || !strings.Contains(e.instLog.String(), `"code":"started"`) || !strings.Contains(e.instLog.String(), `"code":"ok"`) {
		t.Fatalf("install log: %q", e.instLog.String())
	}
}

// Whatever refusals do, the lines of an install stay in the install log, which they never rotate (review N2).
func TestInstallLinesAreNeverLimited(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	for i := 0; i < 3; i++ {
		e.run.pkgs["kingres"] = "0.1.0+pg18-1"
		mustCode(t, e.install(r, fmt.Sprintf("task-%d-server-b", i+1), debName), CodeOK)
	}
	if n := strings.Count(e.instLog.String(), "\n"); n != 6 {
		t.Fatalf("install log: %q", e.instLog.String())
	}
	// a failed install is not limited either: two in a row are two lines
	e.run.pkgs["kingres"] = "0.1.0+pg18-1"
	e.run.failOn = "install"
	mustCode(t, e.install(r, "task-8-server-b", debName), CodeInstall)
	delete(e.run.status, "kingres")
	mustCode(t, e.install(r, "task-9-server-b", debName), CodeInstall)
	if n := strings.Count(e.instLog.String(), `"code":"E_INSTALL"`); n != 2 {
		t.Fatalf("%d lines of failed installs: %q", n, e.instLog.String())
	}
	delete(e.run.status, "kingres")
	e.run.failOn = ""
	mustCode(t, e.install(r, "task-9-server-b", debName), CodeOK)
	if !strings.Contains(e.instLog.String(), `"code":"E_INSTALL"`) {
		t.Fatalf("the failure of an install is not in the install log: %q", e.instLog.String())
	}
}

func TestRotationIsSingleFlight(t *testing.T) {
	dir := testdir.New(t)
	p := filepath.Join(dir, "audit.log")
	if err := os.WriteFile(p, []byte(strings.Repeat("x", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	busy := func() (func(), error) { return nil, ErrBusy }
	f, err := OpenAudit(p, 10, 3, busy) // another process rotates: this one only appends
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := os.Stat(p + ".1"); err == nil {
		t.Fatal("rotated without the lock")
	}
	// the lock is taken and the file is small by then (the other process rotated while this one waited): no second rotation
	if err := os.WriteFile(p, []byte(strings.Repeat("x", 100)), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err = OpenAudit(p, 10, 3, func() (func(), error) {
		return func() {}, os.WriteFile(p, []byte("short"), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if _, err := os.Stat(p + ".1"); err == nil {
		t.Fatal("a small file was rotated")
	}
}

// ---- N1: the copy phase ----

// One request copies at a time, and it takes its turn before it writes anything.
func TestCopyPhaseIsSerialised(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.held[e.cfg.StateDir+"|copy.lock"] = true // another request is copying
	resp := e.install(r, "task-1-server-b", debName)
	mustCode(t, resp, CodeBusy)
	if ents, _ := os.ReadDir(filepath.Join(e.cfg.StateDir, "incoming")); len(ents) != 0 {
		t.Fatalf("something was written without a turn: %v", ents)
	}
	// its turn comes: the slot is taken for the copy and given up before the install
	delete(e.held, e.cfg.StateDir+"|copy.lock")
	var heldDuringInstall bool
	e.run.onInstall = func([]string) { heldDuringInstall = e.held[e.cfg.StateDir+"|copy.lock"] }
	mustCode(t, e.install(r, "task-2-server-b", debName), CodeOK)
	if heldDuringInstall {
		t.Fatal("the copy slot was held during the install")
	}
	if e.held[e.cfg.StateDir+"|copy.lock"] {
		t.Fatal("the copy slot was not given up")
	}
}

// The space is checked inside the slot and again before each file: a disk that fills while the first file is copied stops the second.
func TestSpaceIsCheckedBeforeEachFile(t *testing.T) {
	e := newEnv(t)
	e.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	r := e.goodRelease()
	calls := 0
	e.freeFn = func() uint64 {
		calls++
		if calls >= 3 { // the check inside the slot, the check before the first file, then the disk is full
			return 1 << 20
		}
		return 1 << 40
	}
	mustCode(t, e.install(r, "task-1-server-b", debName, plpythonName), CodeSpace)
	if e.run.installCalls() != 0 {
		t.Fatal("installed")
	}
	if ents, _ := os.ReadDir(filepath.Join(e.cfg.StateDir, "incoming")); len(ents) != 0 {
		t.Fatalf("a copy was left: %v", ents)
	}
}

// ---- N3: the cleaner of leftovers ----

// A run that is alive holds the lock of its directory: its directory is not removed, however old it is.
func TestCleanerSkipsADirectoryThatIsInUse(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	inc := filepath.Join(e.cfg.StateDir, "incoming")
	live, dead := filepath.Join(inc, "r-live"), filepath.Join(inc, "r-dead")
	for _, d := range []string{live, dead} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(d, testNow.Add(-5*time.Hour), testNow.Add(-5*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	e.held[live+"|.run"] = true
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeOK)
	if _, err := os.Stat(live); err != nil {
		t.Fatal("the directory of a run that is alive was removed")
	}
	if _, err := os.Stat(dead); err == nil {
		t.Fatal("the directory of a dead run was not removed")
	}
}

// ---- N10: a question about a request does not take the lock ----

func TestStatusDoesNotTakeTheLock(t *testing.T) {
	e := newEnv(t)
	taken := 0
	e.cfg.Lock = func(string) (func(), error) { taken++; return func() {}, nil }
	e.h = New(*e.cfg)
	if err := e.h.writeRecord(Record{Key: "task-9-server-c", File: debName, SHA256: "x", State: "running", Started: "2026-12-01T09:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	st := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, RequestKey: "task-9-server-c"}, nil)
	if st.State != "interrupted" || taken != 0 {
		t.Fatalf("%+v, lock taken %d times", st, taken)
	}
}

// ---- R1: the dependency check of the Debian packages ----

func depEnv(t *testing.T, depends string) (*env, rel) {
	e := newEnv(t)
	r := e.goodRelease()
	e.run.depends = map[string]string{debName: depends}
	return e, r
}

// The check does not depend on the dry run: here the dry run reports nothing, as it may in real life, and a missing dependency is still refused.
func TestMissingDependencyIsRefusedWithoutTheDryRun(t *testing.T) {
	e, r := depEnv(t, "Depends: libfoo (>= 9), adduser\n")
	resp := e.install(r, "task-1-server-b", debName)
	mustCode(t, resp, CodeDependencies)
	if !strings.Contains(resp.Output, "libfoo") {
		t.Fatalf("the dependency is not named: %q", resp.Output)
	}
	if e.run.installCalls() != 0 {
		t.Fatal("installed")
	}
	for _, c := range e.run.commands() {
		if strings.Contains(c, "--dry-run") {
			t.Fatal("the dry run was reached although the dependency was not met")
		}
	}
}

func TestDependencyRules(t *testing.T) {
	cases := []struct {
		name, depends string
		installed     map[string]string
		ok            bool
	}{
		{"met by an installed package", "Depends: libfoo\n", map[string]string{"libfoo": "1.0"}, true},
		{"met with a version relation", "Depends: libfoo (>= 2.0)\n", map[string]string{"libfoo": "2.5"}, true},
		{"too old", "Depends: libfoo (>= 2.0)\n", map[string]string{"libfoo": "1.5"}, false},
		{"a strict relation", "Depends: libfoo (<< 2.0)\n", map[string]string{"libfoo": "2.0"}, false},
		{"an alternative is enough", "Depends: libbar | libfoo\n", map[string]string{"libfoo": "1.0"}, true},
		{"no alternative is met", "Depends: libbar | libbaz\n", map[string]string{"libfoo": "1.0"}, false},
		{"Pre-Depends count", "Pre-Depends: libfoo\n", nil, false},
		{"a package that is unpacked only does not count", "Depends: libfoo\n", map[string]string{"libfoo": "1.0", "STATUS": "unpacked"}, false},
		{"an architecture qualifier", "Depends: libfoo:any (>= 1.0)\n", map[string]string{"libfoo": "1.0"}, true},
		{"several clauses all need to be met", "Depends: libfoo, libbar\n", map[string]string{"libfoo": "1.0"}, false},
		{"a continuation line", "Depends: libfoo,\n libbar\n", map[string]string{"libfoo": "1.0", "libbar": "1.0"}, true},
		{"a name that is not a package name", "Depends: lib foo;rm -rf\n", map[string]string{"libfoo": "1"}, false},
		{"a version that is not a version", "Depends: libfoo (>= 1;2)\n", map[string]string{"libfoo": "1"}, false},
		{"nothing to meet", "", nil, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, r := depEnv(t, c.depends)
			for n, v := range c.installed {
				if n == "STATUS" {
					continue
				}
				e.run.pkgs[n] = v
				if c.installed["STATUS"] != "" {
					e.run.status[n] = "install ok " + c.installed["STATUS"]
				}
			}
			resp := e.install(r, "task-1-server-b", debName)
			if c.ok {
				mustCode(t, resp, CodeOK)
			} else {
				mustCode(t, resp, CodeDependencies)
			}
		})
	}
}

// A package of the set satisfies a dependency on its own name and version: an optional package needs the main package at the exact new version.
func TestDependencyOnAMemberOfTheSet(t *testing.T) {
	e := newEnv(t)
	e.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	r := e.goodRelease()
	e.run.depends = map[string]string{plpythonName: "Depends: kingres (= 0.2.0+pg18-1), libfoo\n"}
	e.run.pkgs["libfoo"] = "1"
	mustCode(t, e.install(r, "task-1-server-b", debName, plpythonName), CodeOK)
	// the installed main package is the old one: a dependency on the new version is not met by it, only by the set
	e2 := newEnv(t)
	e2.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	r2 := e2.goodRelease()
	e2.run.depends = map[string]string{plpythonName: "Depends: kingres (= 0.9.9+pg18-1)\n"}
	mustCode(t, e2.install(r2, "task-1-server-b", debName, plpythonName), CodeDependencies)
}

// The second line: the dry run of the package manager, when the dependency check passes.
func TestDryRunIsTheSecondLine(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.run.failOn = "dry"
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeDependencies)
}

// ---- N4, N5, N9: keys ----

// A link in the path of a key directory is followed and the directories behind it are checked.
func TestSymlinkInTheKeyPathIsChecked(t *testing.T) {
	dir := testdir.New(t)
	real := filepath.Join(dir, "other", "shipped")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	putShippedKey(t, real, 1)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "other"), link); err != nil {
		t.Skip("symbolic links cannot be made here:", err)
	}
	s := &KeyStore{ShippedDir: filepath.Join(link, "shipped"), AddedDir: filepath.Join(dir, "keys"), CheckOwner: func(fi fs.FileInfo) error {
		if fi.Name() == "other" {
			return fmt.Errorf("a user other than root can write it")
		}
		return nil
	}}
	if _, err := s.Load(); err == nil {
		t.Fatal("a parent behind a link that anybody can write was accepted")
	}
}

func TestRootMayAddAKeyThatWasShippedOnce(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	old := fpOf(t, testPriv(2))
	if err := os.MkdirAll(s.SeenDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.SeenDir, old), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEndorsed(vkey(testPriv(2)), endorse(t, testPriv(1), testPriv(2))); err == nil {
		t.Fatal("the socket path added a key that was shipped once")
	}
	if _, err := s.AddLocal(vkey(testPriv(2)), old); err != nil {
		t.Fatalf("root cannot add a key that was shipped once: %v", err)
	}
}

// A retirement of a key that is not in the set is kept: an endorsement of that key shown later is refused.
func TestRetirementOfAnUnknownKeyIsKept(t *testing.T) {
	s, ship := newStore(t)
	putShippedKey(t, ship, 1)
	putShippedKey(t, ship, 3)
	fp := fpOf(t, testPriv(2))
	if err := s.RetireSigned(fp, retirement(t, testPriv(3), fp)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEndorsed(vkey(testPriv(2)), endorse(t, testPriv(1), testPriv(2))); err == nil {
		t.Fatal("a key whose retirement was recorded was added")
	}
}

// Root can still add a key when a package shipped the retirement of the last one: the local step needs no trusted key.
func TestRootCanAddAKeyWhenNoneIsTrusted(t *testing.T) {
	s, ship := newStore(t)
	a := putShippedKey(t, ship, 1)
	if err := os.WriteFile(filepath.Join(ship, a+".retired"), []byte("retired: 2026-12-01\nby: project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Trusted(); err == nil {
		t.Fatal("a set with every key retired is trusted")
	}
	if _, err := s.AddLocal(vkey(testPriv(2)), fpOf(t, testPriv(2))); err != nil {
		t.Fatal(err)
	}
	if trusted, err := s.Trusted(); err != nil || len(trusted) != 1 {
		t.Fatal(trusted, err)
	}
}

// A link in the path of the key directory (as /var or /lib is on some systems) is followed, and a good target is accepted.
func TestSymlinkInTheKeyPathIsFollowed(t *testing.T) {
	dir := testdir.New(t)
	real := filepath.Join(dir, "other", "shipped")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	putShippedKey(t, real, 1)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "other"), link); err != nil {
		t.Skip("symbolic links cannot be made here:", err)
	}
	s := &KeyStore{ShippedDir: filepath.Join(link, "shipped"), AddedDir: filepath.Join(dir, "keys"), CheckOwner: func(fs.FileInfo) error { return nil }}
	if _, err := s.Trusted(); err != nil {
		t.Fatalf("a key directory behind a link was refused: %v", err)
	}
}
