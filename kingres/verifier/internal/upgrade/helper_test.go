// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/testdir"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/release"
)

const serviceUID = 1001

// testNow is the clock of the tests; the statements are dated around it.
var testNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// testPriv makes a key from a fixed seed: no real key is used or committed.
func testPriv(seed byte) ed25519.PrivateKey {
	s := make([]byte, ed25519.SeedSize)
	for i := range s {
		s[i] = seed
	}
	return ed25519.NewKeyFromSeed(s)
}

func vkey(priv ed25519.PrivateKey) string { return release.VKey(priv.Public().(ed25519.PublicKey)) }

func fpOf(t testing.TB, priv ed25519.PrivateKey) string {
	t.Helper()
	k, err := ParseKeyString(vkey(priv))
	if err != nil {
		t.Fatal(err)
	}
	return Fingerprint(k)
}

// endorse and retirement make statements valid on testNow.
func endorse(t testing.TB, signer, next ed25519.PrivateKey) []byte {
	t.Helper()
	k, _ := ParseKeyString(vkey(next))
	n, err := SignEndorsement(signer, k, testNow.AddDate(0, 0, -1), testNow.AddDate(0, 6, 0))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func retirement(t testing.TB, signer ed25519.PrivateKey, fp string) []byte {
	t.Helper()
	n, err := SignRetirement(signer, fp, testNow.AddDate(0, 0, -1), testNow.AddDate(0, 6, 0))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// exitErr is what the fake runner returns for a program that exits with a status.
type exitErr struct{ code int }

func (e exitErr) Error() string   { return fmt.Sprintf("exit status %d", e.code) }
func (e exitErr) ExitStatus() int { return e.code }

// fakeRunner stands in for dpkg, dpkg-query and dpkg-deb (or rpm). It keeps the installed packages and writes down every command.
type fakeRunner struct {
	mu         sync.Mutex
	calls      [][]string
	pkgs       map[string]string // name -> version for dpkg ("0.1.0+pg18-1"), "version release" for rpm ("0.1.0 1.el9")
	status     map[string]string // name -> dpkg status when it is not "install ok installed"
	describe   map[string]string // base name of a file -> what dpkg-deb or rpm says about it
	arch       string
	failOn     string // "install" makes the install fail; "dry" makes the dry run fail; "noop" makes the install do nothing
	onDescribe func(path string)
	onInstall  func(paths []string)
	installs   [][]string
	rpm        bool
	depends    map[string]string   // base name of a file -> the lines of dpkg-deb --field ("Depends: libfoo (>= 2)")
	multiarch  map[string][]string // package name -> the lines of dpkg-query for it ("i386 install ok installed 1.0")
	compared   [][]string          // the arguments of every dpkg --compare-versions
}

// nameOf reads the package name, the version and the release (rpm) from the base name of a package file of the tests.
func nameOf(rpm bool, base string) (name, version string) {
	if rpm {
		b := strings.TrimSuffix(base, ".x86_64.rpm")
		i := strings.LastIndex(b, "-")
		j := strings.LastIndex(b[:i], "-")
		return b[:j], b[j+1:i] + " " + b[i+1:]
	}
	b := strings.TrimSuffix(base, "_amd64.deb")
	p := strings.SplitN(b, "_", 2)
	return p[0], p[1]
}

func (f *fakeRunner) Run(ctx context.Context, argv []string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string(nil), argv...))
	has := func(s string) bool {
		for _, a := range argv {
			if a == s {
				return true
			}
		}
		return false
	}
	files := func() []string {
		var out []string
		for _, a := range argv[1:] {
			if !strings.HasPrefix(a, "-") {
				out = append(out, a)
			}
		}
		return out
	}
	switch argv[0] {
	case "/usr/bin/dpkg-query":
		if last := argv[len(argv)-1]; last != "kingres*" { // the query of one package by name, for a dependency
			v, ok := f.pkgs[last]
			if !ok {
				return []byte("dpkg-query: no packages found matching " + last + "\n"), exitErr{1}
			}
			st := f.status[last]
			if st == "" {
				st = "install ok installed"
			}
			if lines, ok := f.multiarch[last]; ok { // a library of Multi-Arch: same: one line for each architecture
				return []byte(strings.Join(lines, "\n") + "\n"), nil
			}
			return []byte("amd64 " + st + " " + v + "\n"), nil
		}
		var b strings.Builder
		for n, v := range f.pkgs {
			if !strings.HasPrefix(n, "kingres") { // the glob of the query
				continue
			}
			st := f.status[n]
			if st == "" {
				st = "install ok installed"
			}
			fmt.Fprintf(&b, "%s\t%s\t%s\n", n, st, v)
		}
		if b.Len() == 0 {
			return []byte("dpkg-query: no packages found matching kingres*\n"), exitErr{1}
		}
		return []byte(b.String()), nil
	case "/usr/bin/dpkg-deb":
		if has("--field") {
			return []byte(f.depends[filepath.Base(argv[2])]), nil
		}
		path := argv[len(argv)-1]
		if f.onDescribe != nil {
			f.hook(func() { f.onDescribe(path) })
		}
		if d, ok := f.describe[filepath.Base(path)]; ok {
			return []byte(d + "\n"), nil
		}
		n, v := nameOf(false, filepath.Base(path))
		arch := f.arch
		if arch == "" {
			arch = "amd64"
		}
		if !strings.Contains(strings.Join(argv, " "), "Architecture") { // the dependency check asks for the name and the version only
			return []byte(n + " " + v + "\n"), nil
		}
		return []byte(n + " " + v + " " + arch + "\n"), nil
	case "/usr/bin/dpkg":
		if has("--compare-versions") {
			f.compared = append(f.compared, append([]string(nil), argv...))
			if versionCompare(argv[2], argv[4]) == relationOf(argv[3]) || (argv[3] == "le" && versionCompare(argv[2], argv[4]) <= 0) || (argv[3] == "ge" && versionCompare(argv[2], argv[4]) >= 0) {
				return nil, nil
			}
			return nil, exitErr{1}
		}
		if has("--dry-run") {
			if f.failOn == "dry" {
				return []byte("dpkg: dependency problems prevent configuration of kingres:\n kingres depends on libfoo (>= 9)\n"), exitErr{1}
			}
			return []byte("(Reading database ...)\n"), nil
		}
		ps := files()
		if f.onInstall != nil {
			f.hook(func() { f.onInstall(ps) })
		}
		if f.failOn == "install" {
			f.status["kingres"] = "install ok unpacked"
			return []byte("dpkg: error processing package kingres (--install)\n"), exitErr{1}
		}
		f.installs = append(f.installs, ps)
		if f.failOn == "noop" {
			return nil, nil
		}
		for _, p := range ps {
			n, v := nameOf(false, filepath.Base(p))
			f.pkgs[n] = v
		}
		if f.failOn == "extra" { // the package manager installs a package nobody asked for
			f.pkgs["kingres-jit"] = "0.2.0+pg18-1"
		}
		if f.failOn == "drop" { // the package manager removes an optional package as a side effect
			delete(f.pkgs, "kingres-plpython")
		}
		return []byte("Setting up kingres\n"), nil
	case "/usr/bin/rpm":
		switch {
		case has("--all"):
			var b strings.Builder
			for n, v := range f.pkgs {
				fmt.Fprintf(&b, "%s %s\n", n, v)
			}
			return []byte(b.String()), nil
		case has("--package"):
			base := filepath.Base(argv[len(argv)-1])
			if d, ok := f.describe[base]; ok {
				return []byte(d + "\n"), nil
			}
			n, v := nameOf(true, base)
			return []byte(n + " " + v + " x86_64\n"), nil
		case has("--upgrade") && has("--test"):
			if f.failOn == "dry" {
				return []byte("error: Failed dependencies:\n"), exitErr{1}
			}
			return nil, nil
		case has("--upgrade"):
			ps := files()
			if f.onInstall != nil {
				f.hook(func() { f.onInstall(ps) })
			}
			if f.failOn == "install" {
				return []byte("error: Failed dependencies\n"), exitErr{1}
			}
			f.installs = append(f.installs, ps)
			for _, p := range ps {
				n, v := nameOf(true, filepath.Base(p))
				f.pkgs[n] = v
			}
			return nil, nil
		}
	}
	return nil, fmt.Errorf("fake runner: unexpected command %v", argv)
}

func (f *fakeRunner) commands() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		out = append(out, strings.Join(c, " "))
	}
	return out
}

// installCalls counts the commands that change the system (not the dry runs).
func (f *fakeRunner) installCalls() int {
	n := 0
	for _, c := range f.commands() {
		if (strings.HasPrefix(c, "/usr/bin/dpkg --install") && !strings.Contains(c, "--dry-run")) || (strings.Contains(c, "/usr/bin/rpm --upgrade") && !strings.Contains(c, "--test")) {
			n++
		}
	}
	return n
}

// env is a helper with a state directory, a key set with one shipped key, a fake package manager and an audit buffer.
type env struct {
	t       *testing.T
	dir     string
	h       *Helper
	run     *fakeRunner
	keys    *KeyStore
	audit   *bytes.Buffer
	signer  ed25519.PrivateKey
	locked  bool
	freeFn  func() uint64
	cfg     *Config
	n       int
	held    map[string]bool // the locks that LockFile hands out
	clock   time.Time       // the time of the tests; the tests move it
	instLog *bytes.Buffer
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := testdir.New(t)
	e := &env{held: map[string]bool{}, clock: testNow, instLog: &bytes.Buffer{}, t: t, dir: dir, run: &fakeRunner{pkgs: map[string]string{"kingres": "0.1.0+pg18-1"}, status: map[string]string{}, describe: map[string]string{}}, audit: &bytes.Buffer{}, signer: testPriv(1)}
	ship := filepath.Join(dir, "shipped")
	if err := os.MkdirAll(ship, 0o755); err != nil {
		t.Fatal(err)
	}
	e.putShipped(e.signer)
	e.keys = &KeyStore{ShippedDir: ship, AddedDir: filepath.Join(dir, "state", "keys"), SeenDir: filepath.Join(dir, "state", "seen"),
		CheckOwner: func(fs.FileInfo) error { return nil }, Now: func() time.Time { return testNow }}
	e.freeFn = func() uint64 { return 1 << 40 }
	cfg := Config{
		StateDir: filepath.Join(dir, "state"), Keys: e.keys, Mgr: Dpkg{R: e.run},
		ExpectedUID: func() (int, error) { return serviceUID, nil },
		Lock: func(string) (func(), error) {
			if e.locked {
				return nil, ErrBusy
			}
			return func() {}, nil
		},
		FreeBytes:    func(string) (uint64, error) { return e.freeFn(), nil },
		Audit:        e.audit,
		InstallAudit: e.instLog,
		CopyWait:     50 * time.Millisecond,
		// the install process of the tests is this process: it is alive with the start time "s1", and any other pair is a process that died or an id that was reused
		ProcStart: func(int) string { return "s1" },
		Alive:     func(pid int, start string) bool { return pid == os.Getpid() && start == "s1" },
		LockFile: func(dir, name string) (func(), error) {
			k := dir + "|" + name
			if e.held[k] {
				return nil, ErrBusy
			}
			e.held[k] = true
			return func() { delete(e.held, k) }, nil
		},
		Now:     func() time.Time { return e.clock },
		Version: "test",
	}
	e.cfg = &cfg
	e.h = New(cfg)
	return e
}

func (e *env) putShipped(priv ed25519.PrivateKey) {
	e.t.Helper()
	k, err := ParseKeyString(vkey(priv))
	if err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.dir, "shipped", Fingerprint(k)+".key"), []byte(vkey(priv)+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

// rel is a signed release: the files, the sums and the note.
type rel struct {
	files map[string][]byte
	sums  []byte
	note  []byte
}

func (e *env) release(signer ed25519.PrivateKey, files map[string][]byte) rel {
	e.t.Helper()
	var names []string
	for n := range files {
		names = append(names, n)
	}
	for i := range names {
		for j := i + 1; j < len(names); j++ {
			if names[j] < names[i] {
				names[i], names[j] = names[j], names[i]
			}
		}
	}
	var entries []release.Entry
	for _, n := range names {
		entries = append(entries, release.Entry{Hash: sha256.Sum256(files[n]), Name: n})
	}
	sums, err := release.FormatSums(entries)
	if err != nil {
		e.t.Fatal(err)
	}
	note, err := release.Sign(signer, sums)
	if err != nil {
		e.t.Fatal(err)
	}
	return rel{files: files, sums: sums, note: note}
}

const debName = "kingres_0.2.0+pg18-1_amd64.deb"
const plpythonName = "kingres-plpython_0.2.0+pg18-1_amd64.deb"
const jitName = "kingres-jit_0.2.0+pg18-1_amd64.deb"

func (e *env) goodRelease() rel {
	return e.release(e.signer, map[string][]byte{debName: []byte("package bytes of 0.2.0"), "kingres_0.2.0+pg19-1_amd64.deb": []byte("the other major"),
		plpythonName: []byte("plpython bytes"), jitName: []byte("jit bytes"), "kingres-plperl_0.2.0+pg18-1_amd64.deb": []byte("plperl bytes"),
		"kingres_0.2.1+pg18-1_amd64.deb": []byte("another version"), "kingres-plpython_0.2.1+pg18-1_amd64.deb": []byte("plpython of another version")})
}

// open writes content to a file and returns it open for reading, as the descriptor of a request.
func (e *env) open(content []byte) *os.File {
	e.t.Helper()
	e.n++
	p := filepath.Join(e.dir, fmt.Sprintf("src-%d.bin", e.n))
	if err := os.WriteFile(p, content, 0o600); err != nil {
		e.t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { f.Close() })
	return f
}

func (e *env) req(op, key string, r rel, names ...string) (*Request, []*os.File) {
	var fs []*os.File
	for _, n := range names {
		fs = append(fs, e.open(r.files[n]))
	}
	return &Request{Op: op, RequestKey: key, Files: names, Sums: r.sums, Note: r.note}, fs
}

func (e *env) install(r rel, key string, names ...string) *Response {
	req, fs := e.req(OpInstall, key, r, names...)
	return e.h.Handle(context.Background(), Peer{UID: serviceUID, PID: 77}, req, fs)
}

func mustCode(t *testing.T, resp *Response, code string) {
	t.Helper()
	if resp.Code != code {
		t.Fatalf("code %q (%s), want %q", resp.Code, resp.Message, code)
	}
	if code != CodeOK && resp.OK {
		t.Fatalf("a refusal has ok true")
	}
}

func TestInstallAccepted(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	resp := e.install(r, "task-12-server-b", debName)
	mustCode(t, resp, CodeOK)
	if !resp.OK || resp.State != "done" || !strings.Contains(resp.Installed, "0.2.0-1 pg18") {
		t.Fatalf("response %+v", resp)
	}
	cmds := e.run.commands()
	// read the installed packages, describe the copy, read again under the lock, the dry run, the install, read the result
	if len(cmds) != 8 {
		t.Fatalf("commands: %q", cmds)
	}
	if !strings.HasPrefix(cmds[0], "/usr/bin/dpkg-query --show") || !strings.HasPrefix(cmds[1], "/usr/bin/dpkg-deb --show") || !strings.HasPrefix(cmds[2], "/usr/bin/dpkg-query --show") ||
		!strings.HasPrefix(cmds[5], "/usr/bin/dpkg --install --dry-run") || !strings.HasPrefix(cmds[7], "/usr/bin/dpkg-query --show") {
		t.Fatalf("commands: %q", cmds)
	}
	inst := e.run.calls[6]
	want := []string{"/usr/bin/dpkg", "--install", "--force-confdef", "--force-confold", "--refuse-downgrade"}
	if len(inst) != len(want)+1 || strings.Join(inst[:len(want)], " ") != strings.Join(want, " ") {
		t.Fatalf("the install command is %q", inst)
	}
	// the dry run is the same command with --dry-run after --install
	if got := strings.Join(e.run.calls[5], " "); !strings.HasPrefix(got, "/usr/bin/dpkg --install --dry-run --force-confdef --force-confold --refuse-downgrade ") {
		t.Fatalf("the dry run is %q", got)
	}
	// the file that was installed is a copy under the state directory, with the plain name, and it is gone afterwards
	p := inst[len(inst)-1]
	if !strings.HasPrefix(p, filepath.Join(e.dir, "state", "incoming")) || filepath.Base(p) != debName {
		t.Fatalf("installed path %q", p)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the private copy was not removed")
	}
	if rec, ok := e.h.readRecord("task-12-server-b"); !ok || rec.State != "done" || rec.Code != CodeOK {
		t.Fatalf("record %+v", rec)
	}
	if _, err := os.Stat(e.h.markerPath()); err == nil {
		t.Fatal("the marker of the install is left")
	}
	lines := strings.Split(strings.TrimSpace(e.audit.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"code":"started"`) || !strings.Contains(lines[1], `"code":"ok"`) {
		t.Fatalf("audit: %q", lines)
	}
}

// A set: the main package and the optional packages that are installed, in one command, with the exact argument list.
func TestInstallSet(t *testing.T) {
	e := newEnv(t)
	e.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	e.run.pkgs["kingres-jit"] = "0.1.0+pg18-1"
	r := e.goodRelease()
	resp := e.install(r, "task-13-server-b", debName, plpythonName, jitName)
	mustCode(t, resp, CodeOK)
	for _, n := range []string{"kingres", "kingres-plpython", "kingres-jit"} {
		if e.run.pkgs[n] != "0.2.0+pg18-1" {
			t.Fatalf("%s is %q", n, e.run.pkgs[n])
		}
	}
	if len(e.run.installs) != 1 || len(e.run.installs[0]) != 3 {
		t.Fatalf("installs %q", e.run.installs)
	}
	for i, n := range []string{debName, plpythonName, jitName} {
		if filepath.Base(e.run.installs[0][i]) != n {
			t.Fatalf("the argument %d is %q", i, e.run.installs[0][i])
		}
	}
	// one dry run and one install, each with the three files
	n := 0
	for _, c := range e.run.calls {
		if c[0] == "/usr/bin/dpkg" {
			n++
			if len(c) != 5+3+boolInt(containsStr(c, "--dry-run")) {
				t.Fatalf("command %q", c)
			}
		}
	}
	if n != 2 {
		t.Fatal(n)
	}
	// the record and the audit cover the set
	rec, _ := e.h.readRecord("task-13-server-b")
	if rec.File != strings.Join([]string{debName, plpythonName, jitName}, ",") || strings.Count(rec.SHA256, ",") != 2 {
		t.Fatalf("record %+v", rec)
	}
	if !strings.Contains(e.audit.String(), plpythonName) {
		t.Fatal("the audit line does not name the set")
	}
}

func containsStr(s []string, x string) bool {
	for _, a := range s {
		if a == x {
			return true
		}
	}
	return false
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func TestVerifyDoesNotInstall(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	req, fs := e.req(OpVerify, "", r, debName)
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs)
	mustCode(t, resp, CodeOK)
	if len(resp.SignedBy) != 1 || resp.SignedBy[0] != fpOf(t, e.signer) {
		t.Fatalf("signed by %v", resp.SignedBy)
	}
	if e.run.installCalls() != 0 {
		t.Fatalf("verify installed: %q", e.run.commands())
	}
	// a file that is not the listed one fails verify too
	req, _ = e.req(OpVerify, "", r, debName)
	resp = e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, []*os.File{e.open([]byte("something else"))})
	mustCode(t, resp, CodeHash)
}

// Every refusal below must leave the system as it was: no install command, no record, no marker, no private copy, one audit line.
func TestRefusals(t *testing.T) {
	type tc struct {
		name  string
		code  string
		setup func(e *env, r *rel, req *Request, content *[][]byte, peer *Peer)
	}
	other := testPriv(2)
	one := func(e *env, r *rel, req *Request) { req.Files = []string{debName} }
	_ = one
	cases := []tc{
		{"the caller is not the service user", CodePeer, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { p.UID = 0 }},
		{"another user", CodePeer, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { p.UID = serviceUID + 1 }},
		{"unknown operation", CodeRequest, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Op = "run" }},
		{"no sums", CodeRequest, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Sums = nil }},
		{"a key in an install", CodeRequest, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Key = "x" }},
		{"a short request key", CodeRequest, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.RequestKey = "a" }},
		{"a request key with a slash", CodeRequest, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.RequestKey = "../../etc/passwd" }},
		{"more files than descriptors", CodeRequest, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Files = []string{debName, plpythonName} }},
		{"a path in the file name", CodeName, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Files = []string{"../" + debName} }},
		{"an absolute path", CodeName, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Files = []string{"/opt/" + debName} }},
		{"a name with a space", CodeName, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Files = []string{debName + " "} }},
		{"an rpm name on a Debian system", CodeName, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			req.Files = []string{"kingres-pg18-0.2.0-1.el9.x86_64.rpm"}
		}},
		{"a pre-release name", CodeName, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			req.Files = []string{"kingres_0.2.0-rc1+pg18-1_amd64.deb"}
		}},
		{"a name that is not listed", CodeNotListed, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			req.Files = []string{"kingres_0.2.2+pg18-1_amd64.deb"}
		}},
		{"a note signed by a key that is not trusted", CodeNoteSignature, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			*r = e.release(other, r.files)
			req.Sums, req.Note = r.sums, r.note
		}},
		{"a note that is not a note", CodeNoteMalformed, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { req.Note = []byte("hello\n") }},
		{"the sums were changed after signing", CodeNoteText, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			h := sha256.Sum256([]byte("evil"))
			sums, _ := release.FormatSums([]release.Entry{{Hash: h, Name: debName}})
			req.Sums = sums
		}},
		{"a note that signs a sums text that is not well formed", CodeSums, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			text := []byte("this is not a sums file\n")
			note, err := signNote(e.signer, text)
			if err != nil {
				t.Fatal(err)
			}
			req.Sums, req.Note = text, note
		}},
		{"a file that is not the listed one (a replaced package)", CodeHash, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { (*c)[0] = []byte("not the package") }},
		{"a package of the other major", CodeMajor, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			req.Files = []string{"kingres_0.2.0+pg19-1_amd64.deb"}
			(*c)[0] = r.files[req.Files[0]]
		}},
		{"the same version", CodeNotNewer, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.run.pkgs["kingres"] = "0.2.0+pg18-1" }},
		{"a downgrade (a replayed older package)", CodeNotNewer, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.run.pkgs["kingres"] = "0.3.0+pg18-1" }},
		{"a lower revision of the same version", CodeNotNewer, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.run.pkgs["kingres"] = "0.2.0+pg18-2" }},
		{"nothing is installed", CodeNotInstalled, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.run.pkgs = map[string]string{} }},
		{"an installed package is unpacked and not configured", CodeHalfInstalled, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.run.status["kingres"] = "install ok unpacked"
		}},
		{"an installed package is half configured", CodeHalfInstalled, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.run.status["kingres"] = "install ok half-configured"
		}},
		{"an installed package of the family that the helper does not know", CodeUnknownInstalled, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.run.pkgs["kingres-foo"] = "1.0" }},
		{"another request runs", CodeBusy, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.locked = true }},
		{"no space", CodeSpace, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.freeFn = func() uint64 { return 1 << 20 } }},
		{"the copies of other requests fill the space the helper allows", CodeSpace, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.cfg.MaxIncoming = 8
			e.h = New(*e.cfg)
		}},
		{"a package that says another version than its name", CodeMetadata, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.run.describe[debName] = "kingres 0.9.9+pg18-1 amd64"
		}},
		{"a package for another architecture", CodeMetadata, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.run.arch = "arm64" }},
		{"the package manager's dry run refuses (an unmet dependency)", CodeDependencies, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.run.failOn = "dry" }},
		{"a file larger than the limit", CodeTooLarge, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.cfg.Stat = func(f *os.File) (fs.FileInfo, error) { return fakeInfo{size: 2 << 30}, nil }
			e.h = New(*e.cfg)
		}},
		{"a file that grows past the limit while it is read", CodeTooLarge, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.cfg.MaxFile = 4
			e.cfg.Stat = func(f *os.File) (fs.FileInfo, error) { return fakeInfo{size: 3}, nil }
			e.h = New(*e.cfg)
		}},
		{"a set larger than the limit", CodeTooLarge, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) { e.cfg.MaxSet = 4; e.h = New(*e.cfg) }},
		{"a file that is not a regular file although it has a size (a pipe)", CodeFile, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.cfg.Stat = func(f *os.File) (fs.FileInfo, error) { return fakeInfo{mode: fs.ModeNamedPipe, size: 100}, nil }
			e.h = New(*e.cfg)
		}},
		{"an empty file", CodeFile, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			e.cfg.Stat = func(f *os.File) (fs.FileInfo, error) { return fakeInfo{size: 0}, nil }
			e.h = New(*e.cfg)
		}},
		{"a key set that cannot be read (the shipped directory is gone)", CodeKeys, func(e *env, r *rel, req *Request, c *[][]byte, p *Peer) {
			os.RemoveAll(filepath.Join(e.dir, "shipped"))
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			r := e.goodRelease()
			content := [][]byte{r.files[debName]}
			req := &Request{Op: OpInstall, RequestKey: "task-1-server-b", Files: []string{debName}, Sums: r.sums, Note: r.note}
			peer := Peer{UID: serviceUID, PID: 5}
			c.setup(e, &r, req, &content, &peer)
			var fs []*os.File
			for _, b := range content {
				fs = append(fs, e.open(b))
			}
			resp := e.h.Handle(context.Background(), peer, req, fs)
			mustCode(t, resp, c.code)
			if e.run.installCalls() != 0 {
				t.Fatalf("a refused request installed: %q", e.run.commands())
			}
			if _, ok := e.h.readRecord("task-1-server-b"); ok {
				t.Fatal("a refused request left a record")
			}
			if _, err := os.Stat(e.h.markerPath()); err == nil {
				t.Fatal("a refused request left the marker")
			}
			if n := strings.Count(strings.TrimSpace(e.audit.String()), "\n") + 1; n != 1 || !strings.Contains(e.audit.String(), `"code":"`+c.code+`"`) {
				t.Fatalf("one audit line with the code expected, got %q", e.audit.String())
			}
			if ents, _ := os.ReadDir(filepath.Join(e.dir, "state", "incoming")); len(ents) != 0 {
				t.Fatalf("a private copy was left: %v", ents)
			}
		})
	}
}

// fakeInfo is a file status for the tests of what a descriptor may be.
type fakeInfo struct {
	mode fs.FileMode
	size int64
}

func (f fakeInfo) Name() string       { return "x" }
func (f fakeInfo) Size() int64        { return f.size }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return testNow }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return nil }

func TestSetRules(t *testing.T) {
	r := func(e *env) rel { return e.goodRelease() }
	cases := []struct {
		name      string
		code      string
		installed map[string]string
		files     []string
	}{
		{"an installed optional package is not in the set", CodeSetMissing, map[string]string{"kingres": "0.1.0+pg18-1", "kingres-plpython": "0.1.0+pg18-1"}, []string{debName}},
		{"the set adds an optional package that is not installed", CodeSetExtra, map[string]string{"kingres": "0.1.0+pg18-1"}, []string{debName, plpythonName}},
		{"the set has an optional package and no main package", CodeSet, map[string]string{"kingres": "0.1.0+pg18-1", "kingres-plpython": "0.1.0+pg18-1"}, []string{plpythonName}},
		{"two versions in one set", CodeSet, map[string]string{"kingres": "0.1.0+pg18-1", "kingres-plpython": "0.1.0+pg18-1"}, []string{debName, "kingres-plpython_0.2.1+pg18-1_amd64.deb"}},
		{"an optional package twice", CodeSet, map[string]string{"kingres": "0.1.0+pg18-1", "kingres-plpython": "0.1.0+pg18-1"}, []string{debName, plpythonName, plpythonName}},
		{"a name twice", CodeSet, map[string]string{"kingres": "0.1.0+pg18-1"}, []string{debName, debName}},
		{"two main packages", CodeSet, map[string]string{"kingres": "0.1.0+pg18-1"}, []string{debName, "kingres_0.2.1+pg18-1_amd64.deb"}},
		{"an optional package of another major", CodeSet, map[string]string{"kingres": "0.1.0+pg18-1", "kingres-plpython": "0.1.0+pg18-1"}, []string{debName, "kingres-plpython_0.2.0+pg19-1_amd64.deb"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			rl := r(e)
			rl.files["kingres-plpython_0.2.0+pg19-1_amd64.deb"] = []byte("plpython of the other major")
			rl = e.release(e.signer, rl.files)
			e.run.pkgs = c.installed
			resp := e.install(rl, "task-1-server-b", c.files...)
			mustCode(t, resp, c.code)
			if e.run.installCalls() != 0 {
				t.Fatal("installed")
			}
		})
	}
	// more than eight files
	e := newEnv(t)
	rl := r(e)
	req := &Request{Op: OpInstall, RequestKey: "task-1-server-b", Sums: rl.sums, Note: rl.note}
	var fs []*os.File
	for i := 0; i < 9; i++ {
		req.Files = append(req.Files, fmt.Sprintf("kingres-jit_0.2.%d+pg18-1_amd64.deb", i))
		fs = append(fs, e.open([]byte("x")))
	}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeRequest)
}

func TestNoFileOrNotRegular(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	req := &Request{Op: OpInstall, RequestKey: "task-1-server-b", Files: []string{debName}, Sums: r.sums, Note: r.note}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, nil), CodeRequest)
	d, err := os.Open(e.dir) // a directory is not a package
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, []*os.File{d}), CodeFile)
	empty, _ := os.CreateTemp(e.dir, "empty")
	defer empty.Close()
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, []*os.File{empty}), CodeFile)
	if e.run.installCalls() != 0 {
		t.Fatal("installed")
	}
}

func TestRetiredKeyDoesNotVerify(t *testing.T) {
	e := newEnv(t)
	second := testPriv(2)
	e.putShipped(second)
	r := e.goodRelease() // signed by the first key
	if err := e.keys.Retire(fpOf(t, e.signer), "test"); err != nil {
		t.Fatal(err)
	}
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeNoteSignature)
	r2 := e.release(second, r.files)
	mustCode(t, e.install(r2, "task-2-server-b", debName), CodeOK)
}

// A key that is retired while a request is in flight does not install it: the keys are read again under the lock (review L2).
func TestKeysAreReadAgainUnderTheLock(t *testing.T) {
	e := newEnv(t)
	second := testPriv(2)
	e.putShipped(second)
	r := e.goodRelease()
	e.run.onDescribe = func(string) { // runs after the copy, before the lock
		if err := e.keys.Retire(fpOf(t, e.signer), "test"); err != nil {
			t.Error(err)
		}
	}
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeNoteSignature)
	if e.run.installCalls() != 0 {
		t.Fatal("installed with a key that was retired")
	}
}

// What is installed is read again under the lock: a request that passed the check against the old version does not install on top of a newer one.
func TestInstalledIsReadAgainUnderTheLock(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.run.onDescribe = func(string) { e.run.pkgs["kingres"] = "0.2.0+pg18-1" }
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeNotNewer)
	if e.run.installCalls() != 0 {
		t.Fatal("installed")
	}
}

func TestTwoSignaturesOverlap(t *testing.T) {
	e := newEnv(t)
	second := testPriv(2)
	r := e.goodRelease()
	extra, _ := release.Sign(second, r.sums)
	line2 := strings.SplitN(string(extra), "\n\n", 2)[1]
	r.note = append(append([]byte{}, r.note...), []byte(line2)...)
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeOK)
}

func TestRequestKeyIsIdempotent(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	mustCode(t, e.install(r, "task-12-server-b", debName), CodeOK)
	calls := e.run.installCalls()
	resp := e.install(r, "task-12-server-b", debName)
	mustCode(t, resp, CodeOK)
	if e.run.installCalls() != calls {
		t.Fatal("the same request installed twice")
	}
	r2 := e.release(e.signer, map[string][]byte{debName: []byte("other content")})
	mustCode(t, e.install(r2, "task-12-server-b", debName), CodeRequestKey)
	// the same request after the key that signed it was retired is still answered (it was done), and nothing is installed (review M7)
	e.run.pkgs["kingres"] = "0.2.0+pg18-1"
	second := testPriv(2)
	e.putShipped(second)
	if err := e.keys.Retire(fpOf(t, e.signer), "test"); err != nil {
		t.Fatal(err)
	}
	// with the signing key retired the sums no longer verify, and the answer is a refusal: a replay is not served from the record without a valid note
	mustCode(t, e.install(r, "task-12-server-b", debName), CodeNoteSignature)
}

// A run that is still going is not repeated and is not "interrupted": the caller waits (review M7).

// An install that died leaves the marker, and no request, with any request key, installs until root has looked and cleared it (review L9).

func TestInstallFailureIsRecordedAndMayBeRetried(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.run.failOn = "install"
	resp := e.install(r, "task-3-server-b", debName)
	mustCode(t, resp, CodeInstall)
	if !strings.Contains(resp.Output, "error processing package") || !strings.Contains(resp.Message, "not completely installed") {
		t.Fatalf("no excerpt or no hint: %+v", resp)
	}
	if rec, _ := e.h.readRecord("task-3-server-b"); rec.State != "failed" {
		t.Fatalf("record %+v", rec)
	}
	if _, err := os.Stat(e.h.markerPath()); err == nil {
		t.Fatal("the marker of a finished (failed) install is left")
	}
	// the package is half installed now: status says so with its own code, and a new request is refused with it
	st := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, nil)
	mustCode(t, st, CodeHalfInstalled)
	if len(st.Keys) != 1 {
		t.Fatalf("status without the keys: %+v", st)
	}
	mustCode(t, e.install(r, "task-3-server-b", debName), CodeHalfInstalled)
	// the operator completed it by hand; the same request runs again
	delete(e.run.status, "kingres")
	e.run.failOn = ""
	mustCode(t, e.install(r, "task-3-server-b", debName), CodeOK)
}

func TestPostcheckCatchesAnInstallThatDidNotTakeEffect(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.run.failOn = "noop"
	mustCode(t, e.install(r, "task-4-server-b", debName), CodePostcheck)
}

// The package manager installs the private copy, not the file that the caller still holds: a caller that changes its file after the checks gets nothing.
func TestFileChangedAfterVerificationIsNotInstalled(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	f := e.open(r.files[debName])
	src := f.Name()
	e.run.onDescribe = func(string) {
		if err := os.WriteFile(src, []byte("malicious replacement"), 0o600); err != nil {
			t.Error(err)
		}
	}
	var installedSum [32]byte
	e.run.onInstall = func(paths []string) {
		b, err := os.ReadFile(paths[0])
		if err != nil {
			t.Error(err)
		}
		installedSum = sha256.Sum256(b)
	}
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpInstall, RequestKey: "task-5-server-b", Files: []string{debName}, Sums: r.sums, Note: r.note}, []*os.File{f})
	mustCode(t, resp, CodeOK)
	if installedSum != sha256.Sum256(r.files[debName]) {
		t.Fatal("what was installed is not the file that was verified")
	}
}

// A copy that stalls is given up at its deadline and does not hold the lock (review M4).
func TestStalledCopyTimesOutWithoutTheLock(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { wr.Close(); rd.Close() })
	e.cfg.Stat = func(f *os.File) (fs.FileInfo, error) { return fakeInfo{size: 10}, nil }
	e.cfg.CopyTimeout = func(int64) time.Duration { return 200 * time.Millisecond }
	lockTaken := false
	e.cfg.Lock = func(string) (func(), error) { lockTaken = true; return func() {}, nil }
	e.h = New(*e.cfg)
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpInstall, RequestKey: "task-6-server-b", Files: []string{debName}, Sums: r.sums, Note: r.note}, []*os.File{rd})
	mustCode(t, resp, CodeTimeout)
	if lockTaken {
		t.Fatal("the lock was taken before the copy ended")
	}
	rd2, wr2, _ := os.Pipe()
	t.Cleanup(func() { wr2.Close(); rd2.Close() })
	resp = e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpVerify, Files: []string{debName}, Sums: r.sums, Note: r.note}, []*os.File{rd2})
	mustCode(t, resp, CodeTimeout)
}

func TestStaleIncomingIsCleaned(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	inc := filepath.Join(e.cfg.StateDir, "incoming")
	old, young := filepath.Join(inc, "r-old"), filepath.Join(inc, "r-young")
	for _, d := range []string{old, young} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, testNow.Add(-3*time.Hour), testNow.Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(young, testNow, testNow); err != nil {
		t.Fatal(err)
	}
	mustCode(t, e.install(r, "task-7-server-b", debName), CodeOK)
	if _, err := os.Stat(old); err == nil {
		t.Fatal("a leftover of a run that died was not removed")
	}
	if _, err := os.Stat(young); err != nil {
		t.Fatal("a young directory was removed")
	}
}

func TestStatus(t *testing.T) {
	e := newEnv(t)
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, nil)
	mustCode(t, resp, CodeOK)
	if resp.Helper != "test" || !strings.Contains(resp.Installed, "0.1.0-1 pg18") || len(resp.Keys) != 1 || resp.Keys[0].Fingerprint != fpOf(t, e.signer) || resp.Keys[0].Retired {
		t.Fatalf("%+v", resp)
	}
	resp = e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, RequestKey: "task-77-server-b"}, nil)
	if resp.State != "unknown" {
		t.Fatalf("%+v", resp)
	}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: 0}, &Request{Op: OpStatus}, nil), CodePeer)
	f := e.open([]byte("zzzz"))
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, []*os.File{f}), CodeRequest)
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, Files: []string{debName}}, nil), CodeRequest)
}

// One file in the key directories that is not a key file does not make the set unreadable; it is reported (review L8).
func TestStrayFileIsReported(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(filepath.Join(e.dir, "shipped", "kingres.key.dpkg-new"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, nil)
	mustCode(t, resp, CodeOK)
	if len(resp.Strays) != 1 || !strings.Contains(resp.Strays[0], "dpkg-new") || len(resp.Keys) != 1 {
		t.Fatalf("%+v", resp)
	}
	r := e.goodRelease()
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeOK)
}

func TestKeyAddAndRetireThroughTheHelper(t *testing.T) {
	e := newEnv(t)
	next := testPriv(3)
	ctx := context.Background()
	peer := Peer{UID: serviceUID}
	resp := e.h.Handle(ctx, peer, &Request{Op: OpKeyAdd, Key: vkey(next), Endorsement: []byte("nothing")}, nil)
	mustCode(t, resp, CodeKeyNoEndorse)
	if !strings.Contains(resp.Message, "by root") {
		t.Fatal(resp.Message)
	}
	endorsement := endorse(t, e.signer, next)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyAdd, Key: vkey(next), Endorsement: endorsement}, nil), CodeOK)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyAdd, Key: vkey(next), Endorsement: endorsement}, nil), CodeKeyExists)
	r := e.release(next, map[string][]byte{debName: []byte("new key release")})
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeOK)
	// retirement over the socket needs the project's statement, signed by another trusted key
	oldFP := fpOf(t, e.signer)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: oldFP, Statement: []byte("x")}, nil), CodeStatement)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: oldFP, Statement: retirement(t, e.signer, oldFP)}, nil), CodeStatement)         // its own signature
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: oldFP}, nil), CodeRequest)                                                      // no statement
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: fpOf(t, next), Statement: retirement(t, e.signer, oldFP)}, nil), CodeStatement) // for another key
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: oldFP, Statement: retirement(t, next, oldFP)}, nil), CodeOK)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: strings.Repeat("0", 64), Statement: retirement(t, next, strings.Repeat("0", 64))}, nil), CodeOK)
	// the retired key's statement retires nothing any more, and the last key cannot be retired by itself
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: fpOf(t, next), Statement: retirement(t, e.signer, fpOf(t, next))}, nil), CodeStatement)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: "xyz", Statement: []byte("x")}, nil), CodeRequest)
	mustCode(t, e.h.Handle(ctx, Peer{UID: 0}, &Request{Op: OpKeyRetire, Fingerprint: fpOf(t, next), Statement: []byte("x")}, nil), CodePeer)
	e.locked = true
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: oldFP, Statement: retirement(t, next, oldFP)}, nil), CodeBusy)
}

// An old endorsement does not bring back a key that the project dropped (review M3).
func TestEndorsementReplayOfADroppedKey(t *testing.T) {
	e := newEnv(t)
	old := testPriv(5)
	e.putShipped(old)
	r := e.goodRelease()
	mustCode(t, e.install(r, "task-1-server-b", debName), CodeOK) // records the shipped keys as seen
	// a later package no longer ships the old key
	if err := os.Remove(filepath.Join(e.dir, "shipped", fpOf(t, old)+".key")); err != nil {
		t.Fatal(err)
	}
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpKeyAdd, Key: vkey(old), Endorsement: endorse(t, e.signer, old)}, nil)
	mustCode(t, resp, CodeKeyWithdrawn)
	// a key that a package ships as retired is not added either, and it is not trusted
	gone := testPriv(6)
	if err := os.WriteFile(filepath.Join(e.dir, "shipped", fpOf(t, gone)+".retired"), []byte("retired: 2026-12-01\nby: project\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resp = e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpKeyAdd, Key: vkey(gone), Endorsement: endorse(t, e.signer, gone)}, nil)
	mustCode(t, resp, CodeKeyWithdrawn)
}

func TestExpiredAndFutureEndorsementsAreRefused(t *testing.T) {
	e := newEnv(t)
	next := testPriv(3)
	k, _ := ParseKeyString(vkey(next))
	mk := func(created, notAfter time.Time) []byte {
		n, err := SignEndorsement(e.signer, k, created, notAfter)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	cases := map[string][]byte{
		"expired":               mk(testNow.AddDate(-1, 0, 0), testNow.AddDate(0, 0, -10)),
		"created in the future": mk(testNow.AddDate(0, 0, 30), testNow.AddDate(0, 6, 0)),
		"longer than the limit": mk(testNow.AddDate(0, 0, -1), testNow.AddDate(3, 0, 0)),
		"ends before it starts": mk(testNow.AddDate(0, 0, -1), testNow.AddDate(0, 0, -5)),
	}
	for name, n := range cases {
		resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpKeyAdd, Key: vkey(next), Endorsement: n}, nil)
		if resp.Code != CodeKeyNoEndorse {
			t.Errorf("%s: %s", name, resp.Code)
		}
	}
}

func TestOpenAuditRotates(t *testing.T) {
	dir := testdir.New(t)
	p := filepath.Join(dir, "audit.log")
	for i := 0; i < 7; i++ {
		f, err := OpenAudit(p, 10, 3, func() (func(), error) { return func() {}, nil })
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(f, "line number %d is longer than ten bytes\n", i)
		f.Close()
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 4 {
		t.Fatalf("%d files", len(ents))
	}
	b, _ := os.ReadFile(p + ".1")
	if !strings.Contains(string(b), "number 5") {
		t.Fatalf("audit.log.1: %q", b)
	}
	if _, err := os.Stat(p + ".4"); err == nil {
		t.Fatal("more files than kept")
	}
}

func TestRPM(t *testing.T) {
	e := newEnv(t)
	e.run.rpm = true
	e.run.pkgs = map[string]string{"kingres-pg18": "0.1.0 1.el9"}
	e.cfg.Mgr = RPM{R: e.run}
	e.h = New(*e.cfg)
	name := "kingres-pg18-0.2.0-1.el9.x86_64.rpm"
	fc := "kingres-pg18-0.2.0-1.fc45.x86_64.rpm"
	r := e.release(e.signer, map[string][]byte{name: []byte("rpm bytes"), fc: []byte("fedora rpm"), "kingres-pg18-plpython-0.2.0-1.el9.x86_64.rpm": []byte("plpython rpm"), "kingres-pg18-devel-0.2.0-1.el9.x86_64.rpm": []byte("devel")})
	mustCode(t, e.install(r, "task-1-server-b", fc), CodePlatform)
	resp := e.install(r, "task-2-server-b", name)
	mustCode(t, resp, CodeOK)
	var up, test []string
	for _, c := range e.run.calls {
		if containsStr(c, "--upgrade") && containsStr(c, "--test") {
			test = c
		} else if containsStr(c, "--upgrade") {
			up = c
		}
	}
	if len(up) != 3 || up[0] != "/usr/bin/rpm" || up[1] != "--upgrade" || filepath.Base(up[2]) != name || len(test) != 4 || test[2] != "--test" {
		t.Fatalf("the install command is %q, the test %q", up, test)
	}
	mustCode(t, e.install(r, "task-3-server-b", debName), CodeName)
	// a set of two on RPM: the main package and an installed devel package, one command
	e.run.pkgs = map[string]string{"kingres-pg18": "0.1.0 1.el9", "kingres-pg18-devel": "0.1.0 1.el9"}
	devel := "kingres-pg18-devel-0.2.0-1.el9.x86_64.rpm"
	mustCode(t, e.install(r, "task-4-server-b", name, devel), CodeOK)
	last := e.run.installs[len(e.run.installs)-1]
	if len(last) != 2 || filepath.Base(last[0]) != name || filepath.Base(last[1]) != devel {
		t.Fatalf("%q", last)
	}
	// a metadata mismatch on RPM is refused too
	e.run.pkgs = map[string]string{"kingres-pg18": "0.1.0 1.el9"}
	e.run.describe[name] = "kingres-pg18 0.9.9 1.el9 x86_64"
	mustCode(t, e.install(r, "task-5-server-b", name), CodeMetadata)
	// an installed package of the family that RPM does not know (an extension package) stops the upgrade
	delete(e.run.describe, name)
	e.run.pkgs["kingres-pg18-pgvector"] = "0.8.7 1.el9"
	mustCode(t, e.install(r, "task-6-server-b", name), CodeUnknownInstalled)
	// two versions of the main package at once (an interrupted transaction)
	e.run.pkgs = map[string]string{"kingres-pg18": "0.1.0 1.el9"}
	e.run.rpm = true
}

func TestHashOfTheCopyIsWhatIsChecked(t *testing.T) {
	var w bytes.Buffer
	sum, n, err := CopyHash(&w, strings.NewReader("abcdef"), 6)
	if err != nil || n != 6 || sum != sha256.Sum256([]byte("abcdef")) || w.String() != "abcdef" {
		t.Fatal(sum, n, err)
	}
	if _, _, err := CopyHash(io.Discard, strings.NewReader("abcdefg"), 6); !errors.Is(err, ErrFileTooLarge) {
		t.Fatal(err)
	}
}

// A package manager that removes an installed optional package as a side effect is caught by the check of the result (ADR 0046: no removal).
func TestPostcheckCatchesARemovedOptionalPackage(t *testing.T) {
	e := newEnv(t)
	e.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	e.run.pkgs["kingres-jit"] = "0.1.0+pg18-1"
	e.run.failOn = "drop"
	r := e.goodRelease()
	mustCode(t, e.install(r, "task-8-server-b", debName, plpythonName, jitName), CodePostcheck)
}

func TestPostcheckCatchesAnExtraPackage(t *testing.T) {
	e := newEnv(t)
	e.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	e.run.failOn = "extra"
	r := e.goodRelease()
	mustCode(t, e.install(r, "task-9-server-b", debName, plpythonName), CodePostcheck)
}

// versionCompare compares two versions of the tests, which are dotted numbers with an optional "+pgNN-R" tail, as numbers.
func versionCompare(a, b string) int {
	na, nb := numbersOf(a), numbersOf(b)
	for i := 0; i < len(na) || i < len(nb); i++ {
		var x, y int
		if i < len(na) {
			x = na[i]
		}
		if i < len(nb) {
			y = nb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func numbersOf(v string) []int {
	var out []int
	cur, in := 0, false
	for _, c := range v {
		if c >= '0' && c <= '9' {
			cur, in = cur*10+int(c-'0'), true
		} else if in {
			out = append(out, cur)
			cur, in = 0, false
		}
	}
	if in {
		out = append(out, cur)
	}
	return out
}

func relationOf(rel string) int {
	switch rel {
	case "lt":
		return -1
	case "gt":
		return 1
	}
	return 0
}

// hook runs a hook of a test without the lock of the fake, which the hook may need again (it asks the helper, which runs the fake); the lock is taken
// again even if the hook panics (a test that makes an install die).
func (f *fakeRunner) hook(fn func()) {
	f.mu.Unlock()
	defer f.mu.Lock()
	fn()
}

// A verify with the check (phase 19, found by the first cluster run: the preflight needs the dry run of the package manager, which a plain verify does not make): the set is
// copied, the package manager's dependency check and dry run run on the copy under the lock, and nothing is installed, recorded or marked; a dry run that refuses is E_DEPENDENCIES
// and leaves the system as it was.
func TestVerifyWithTheCheckRunsTheDryRunAndChangesNothing(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	req, fs := e.req(OpVerify, "", r, debName)
	req.Check = true
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs)
	mustCode(t, resp, CodeOK)
	if e.run.installCalls() != 0 {
		t.Fatalf("the check installed: %q", e.run.commands())
	}
	dry := 0
	for _, c := range e.run.commands() {
		if strings.Contains(c, "--dry-run") {
			dry++
		}
	}
	if dry != 1 {
		t.Errorf("%d dry runs: %q", dry, e.run.commands())
	}
	if _, err := os.Stat(e.h.markerPath()); err == nil {
		t.Error("the check left the marker of an install")
	}
	// a plain verify makes no dry run
	e2 := newEnv(t)
	req, fs = e2.req(OpVerify, "", e2.goodRelease(), debName)
	mustCode(t, e2.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeOK)
	for _, c := range e2.run.commands() {
		if strings.Contains(c, "--dry-run") {
			t.Errorf("a plain verify made a dry run: %q", c)
		}
	}
	// the dry run refuses: E_DEPENDENCIES, nothing installed, nothing marked, and the next check is not blocked
	e3 := newEnv(t)
	r3 := e3.goodRelease()
	e3.run.failOn = "dry"
	req, fs = e3.req(OpVerify, "", r3, debName)
	req.Check = true
	mustCode(t, e3.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeDependencies)
	if e3.run.installCalls() != 0 {
		t.Error("an install was made after a refused check")
	}
	if _, err := os.Stat(e3.h.markerPath()); err == nil {
		t.Error("a refused check left a marker")
	}
	e3.run.failOn = ""
	req, fs = e3.req(OpVerify, "", r3, debName)
	req.Check = true
	mustCode(t, e3.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeOK)
	// a request key is still not for a verify, and a check is not for an install
	req, fs = e3.req(OpVerify, "abcdefgh", r3, debName)
	req.Check = true
	mustCode(t, e3.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeRequest)
}

// From 0.5.0 the checksums of a release are several signed files: a request carries the first as Sums and Note and the others in More; the helper verifies each with the trusted
// keys, joins the entries, and refuses a name that two of them list, a part of another key and a status call that carries parts.
func TestVerifyWithTheSumsInParts(t *testing.T) {
	e := newEnv(t)
	full := e.goodRelease()
	partOf := func(signer ed25519.PrivateKey, names ...string) rel {
		files := map[string][]byte{}
		for _, n := range names {
			files[n] = full.files[n]
		}
		return e.release(signer, files)
	}
	other := partOf(e.signer, "kingres_0.2.0+pg19-1_amd64.deb", "kingres_0.2.1+pg18-1_amd64.deb")
	pkgs := partOf(e.signer, debName)
	req, fs := e.req(OpVerify, "", full, debName)
	req.Sums, req.Note = other.sums, other.note
	req.More = []SignedSums{{Sums: pkgs.sums, Note: pkgs.note}}
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs)
	mustCode(t, resp, CodeOK)
	if len(resp.SignedBy) != 1 {
		t.Errorf("both parts are signed by one key, listed once: %v", resp.SignedBy)
	}
	// without the part that lists the package it is not listed
	req, fs = e.req(OpVerify, "", full, debName)
	req.Sums, req.Note = other.sums, other.note
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeNotListed)
	// a name in two parts
	dup := partOf(e.signer, debName, "kingres_0.2.1+pg18-1_amd64.deb")
	req, fs = e.req(OpVerify, "", full, debName)
	req.Sums, req.Note = other.sums, other.note
	req.More = []SignedSums{{Sums: dup.sums, Note: dup.note}}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeSums)
	// a part that no trusted key signed
	untrusted := partOf(testPriv(9), debName)
	req, fs = e.req(OpVerify, "", full, debName)
	req.Sums, req.Note = other.sums, other.note
	req.More = []SignedSums{{Sums: untrusted.sums, Note: untrusted.note}}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeNoteSignature)
	// a note over other text, and too many parts
	req, fs = e.req(OpVerify, "", full, debName)
	req.Sums, req.Note = other.sums, other.note
	req.More = []SignedSums{{Sums: pkgs.sums, Note: other.note}}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeNoteText)
	req, fs = e.req(OpVerify, "", full, debName)
	req.Sums, req.Note = other.sums, other.note
	for i := 0; i <= MaxMoreSums; i++ {
		req.More = append(req.More, SignedSums{Sums: pkgs.sums, Note: pkgs.note})
	}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, fs), CodeRequest)
	// the other operations take no parts
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, More: []SignedSums{{Sums: pkgs.sums, Note: pkgs.note}}}, nil), CodeRequest)
}
