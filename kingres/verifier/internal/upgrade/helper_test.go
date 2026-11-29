// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

// exitErr is what the fake runner returns for a program that exits with a status.
type exitErr struct{ code int }

func (e exitErr) Error() string   { return fmt.Sprintf("exit status %d", e.code) }
func (e exitErr) ExitStatus() int { return e.code }

// fakeRunner stands in for dpkg, dpkg-query and dpkg-deb (or rpm). It keeps the installed version and writes down every command.
type fakeRunner struct {
	mu             sync.Mutex
	calls          [][]string
	installed      string // the Version field dpkg-query reports; "" means not installed
	describe       string // the Version dpkg-deb reports for a file; "" means the version in the file name
	arch           string
	failOn         string // "install" makes the install fail
	onDescribe     func(path string)
	onInstall      func(path string) // runs when dpkg --install starts
	installedPaths []string
	rpm            bool
	rpmInstalled   string // "NAME VERSION RELEASE" lines
}

func (f *fakeRunner) Run(ctx context.Context, argv []string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string(nil), argv...))
	switch argv[0] {
	case "/usr/bin/dpkg-query":
		if f.installed == "" {
			return []byte("dpkg-query: no packages found matching kingres\n"), exitErr{1}
		}
		return []byte("install ok installed\t" + f.installed + "\n"), nil
	case "/usr/bin/dpkg-deb":
		path := argv[len(argv)-1]
		if f.onDescribe != nil {
			f.onDescribe(path)
		}
		v := f.describe
		if v == "" {
			v = strings.TrimPrefix(strings.TrimSuffix(filepath.Base(path), "_amd64.deb"), "kingres_")
		}
		arch := f.arch
		if arch == "" {
			arch = "amd64"
		}
		return []byte("kingres " + v + " " + arch + "\n"), nil
	case "/usr/bin/dpkg":
		if f.onInstall != nil {
			f.onInstall(argv[len(argv)-1])
		}
		if f.failOn == "install" {
			return []byte("dpkg: error processing package kingres (--install)\n"), exitErr{1}
		}
		f.installedPaths = append(f.installedPaths, argv[len(argv)-1])
		base := strings.TrimSuffix(filepath.Base(argv[len(argv)-1]), "_amd64.deb")
		f.installed = strings.TrimPrefix(base, "kingres_")
		if f.describe != "" {
			f.installed = f.describe
		}
		return []byte("Setting up kingres\n"), nil
	case "/usr/bin/rpm":
		for _, a := range argv {
			switch a {
			case "--all":
				return []byte(f.rpmInstalled), nil
			case "--package":
				return []byte(f.describe + "\n"), nil
			case "--upgrade":
				if f.failOn == "install" {
					return []byte("error: Failed dependencies\n"), exitErr{1}
				}
				// the installed package becomes what the file says
				base := strings.TrimSuffix(filepath.Base(argv[len(argv)-1]), ".x86_64.rpm")
				f.rpmInstalled = rpmLineOf(base)
				return nil, nil
			}
		}
	}
	return nil, fmt.Errorf("fake runner: unexpected command %v", argv)
}

// rpmLineOf turns "kingres-pg18-0.2.0-1.el9" into "kingres-pg18 0.2.0 1.el9".
func rpmLineOf(base string) string {
	i := strings.LastIndex(base, "-")
	j := strings.LastIndex(base[:i], "-")
	return base[:j] + " " + base[j+1:i] + " " + base[i+1:] + "\n"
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

func (f *fakeRunner) installCalls() int {
	n := 0
	for _, c := range f.commands() {
		if strings.HasPrefix(c, "/usr/bin/dpkg --install") || strings.Contains(c, "/usr/bin/rpm --upgrade") {
			n++
		}
	}
	return n
}

// env is a helper with a state directory, a key set with one shipped key, a fake package manager and an audit buffer.
type env struct {
	t      *testing.T
	dir    string
	h      *Helper
	run    *fakeRunner
	keys   *KeyStore
	audit  *bytes.Buffer
	signer ed25519.PrivateKey
	locked bool
	freeFn func() uint64
	cfg    *Config
	n      int
}

func newEnv(t *testing.T) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{t: t, dir: dir, run: &fakeRunner{installed: "0.1.0+pg18-1"}, audit: &bytes.Buffer{}, signer: testPriv(1)}
	ship := filepath.Join(dir, "shipped")
	if err := os.MkdirAll(ship, 0o755); err != nil {
		t.Fatal(err)
	}
	e.putShipped(e.signer)
	e.keys = &KeyStore{ShippedDir: ship, AddedDir: filepath.Join(dir, "state", "keys"), CheckOwner: func(fs.FileInfo) error { return nil }}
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
		FreeBytes: func(string) (uint64, error) { return e.freeFn(), nil },
		Audit:     e.audit,
		Now:       func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) },
		Version:   "test",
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
	// stable order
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

func (e *env) goodRelease() rel {
	return e.release(e.signer, map[string][]byte{debName: []byte("package bytes of 0.2.0"), "kingres_0.2.0+pg19-1_amd64.deb": []byte("the other major")})
}

// open writes content to a file and returns it open for reading, as the descriptor of a request.
func (e *env) open(content []byte) (*os.File, string) {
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
	return f, p
}

func (e *env) install(r rel, name, key string, content []byte) *Response {
	f, _ := e.open(content)
	return e.h.Handle(context.Background(), Peer{UID: serviceUID, PID: 77}, &Request{Op: OpInstall, RequestKey: key, FileName: name, Sums: r.sums, Note: r.note}, f)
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
	resp := e.install(r, debName, "task-12-server-b", r.files[debName])
	mustCode(t, resp, CodeOK)
	if !resp.OK || resp.State != "done" || !strings.Contains(resp.Installed, "0.2.0-1 pg18") {
		t.Fatalf("response %+v", resp)
	}
	cmds := e.run.commands()
	// exactly: read the installed package, describe the private copy, install the private copy, read the installed package again
	if len(cmds) != 4 {
		t.Fatalf("commands: %q", cmds)
	}
	if !strings.HasPrefix(cmds[0], "/usr/bin/dpkg-query --show") || !strings.HasPrefix(cmds[1], "/usr/bin/dpkg-deb --show") || !strings.HasPrefix(cmds[3], "/usr/bin/dpkg-query --show") {
		t.Fatalf("commands: %q", cmds)
	}
	inst := e.run.calls[2]
	want := []string{"/usr/bin/dpkg", "--install", "--force-confdef", "--force-confold", "--refuse-downgrade"}
	if len(inst) != len(want)+1 || strings.Join(inst[:len(want)], " ") != strings.Join(want, " ") {
		t.Fatalf("the install command is %q", inst)
	}
	// the file that was installed is a copy under the state directory, with the plain name, and it is gone afterwards
	p := inst[len(inst)-1]
	if !strings.HasPrefix(p, filepath.Join(e.dir, "state", "incoming")) || filepath.Base(p) != debName {
		t.Fatalf("installed path %q", p)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the private copy was not removed")
	}
	// the record is done and the audit has a start line and an end line
	if rec, ok := e.h.readRecord("task-12-server-b"); !ok || rec.State != "done" || rec.Code != CodeOK {
		t.Fatalf("record %+v", rec)
	}
	lines := strings.Split(strings.TrimSpace(e.audit.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"code":"started"`) || !strings.Contains(lines[1], `"code":"ok"`) {
		t.Fatalf("audit: %q", lines)
	}
}

func TestVerifyDoesNotInstall(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	f, _ := e.open(r.files[debName])
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpVerify, FileName: debName, Sums: r.sums, Note: r.note}, f)
	mustCode(t, resp, CodeOK)
	if len(resp.SignedBy) != 1 || resp.SignedBy[0] != fpOf(t, e.signer) {
		t.Fatalf("signed by %v", resp.SignedBy)
	}
	if e.run.installCalls() != 0 {
		t.Fatalf("verify installed: %q", e.run.commands())
	}
	// a file that is not the listed one fails verify too
	f2, _ := e.open([]byte("something else"))
	resp = e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpVerify, FileName: debName, Sums: r.sums, Note: r.note}, f2)
	mustCode(t, resp, CodeHash)
}

// Every refusal below must leave the system as it was: no install command, no record.
func TestRefusals(t *testing.T) {
	type tc struct {
		name  string
		code  string
		setup func(e *env, r *rel, req *Request, content *[]byte, peer *Peer)
	}
	other := testPriv(2)
	cases := []tc{
		{"the caller is not the service user", CodePeer, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { p.UID = 0 }},
		{"another user", CodePeer, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { p.UID = serviceUID + 1 }},
		{"unknown operation", CodeRequest, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.Op = "run" }},
		{"no sums", CodeRequest, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.Sums = nil }},
		{"a key in an install", CodeRequest, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.Key = "x" }},
		{"a short request key", CodeRequest, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.RequestKey = "a" }},
		{"a request key with a slash", CodeRequest, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.RequestKey = "../../etc/passwd" }},
		{"a path in the file name", CodeName, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.FileName = "../" + debName }},
		{"an absolute path", CodeName, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.FileName = "/opt/" + debName }},
		{"a name with a space", CodeName, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) {
			req.FileName = "kingres_0.2.0+pg18-1_amd64.deb "
		}},
		{"an rpm name on a Debian system", CodeName, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) {
			req.FileName = "kingres-pg18-0.2.0-1.el9.x86_64.rpm"
		}},
		{"a pre-release name", CodeName, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) {
			req.FileName = "kingres_0.2.0-rc1+pg18-1_amd64.deb"
		}},
		{"a name that is not listed", CodeNotListed, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) {
			req.FileName = "kingres_0.2.1+pg18-1_amd64.deb"
		}},
		{"a note signed by a key that is not trusted", CodeNoteSignature, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) {
			*r = e.release(other, r.files)
			req.Sums, req.Note = r.sums, r.note
		}},
		{"a note that is not a note", CodeNoteMalformed, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { req.Note = []byte("hello\n") }},
		{"the sums were changed after signing", CodeNoteText, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) {
			h := sha256.Sum256([]byte("evil"))
			sums, _ := release.FormatSums([]release.Entry{{Hash: h, Name: debName}})
			req.Sums = sums
		}},
		{"a file that is not the listed one (a replaced package)", CodeHash, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { *c = []byte("not the package") }},
		{"a package of the other major", CodeMajor, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) {
			req.FileName = "kingres_0.2.0+pg19-1_amd64.deb"
			*c = r.files[req.FileName]
		}},
		{"the same version", CodeNotNewer, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.run.installed = "0.2.0+pg18-1" }},
		{"a downgrade (a replayed older package)", CodeNotNewer, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.run.installed = "0.3.0+pg18-1" }},
		{"a lower revision of the same version", CodeNotNewer, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.run.installed = "0.2.0+pg18-2" }},
		{"nothing is installed", CodeNotInstalled, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.run.installed = "" }},
		{"another request runs", CodeBusy, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.locked = true }},
		{"no space", CodeSpace, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.freeFn = func() uint64 { return 1 << 20 } }},
		{"a package that says another version than its name", CodeMetadata, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.run.describe = "0.9.9+pg18-1" }},
		{"a package for another architecture", CodeMetadata, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.run.arch = "arm64" }},
		{"the file is larger than the limit", CodeTooLarge, func(e *env, r *rel, req *Request, c *[]byte, p *Peer) { e.cfg.MaxFile = 4; e.h = New(*e.cfg) }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			r := e.goodRelease()
			content := r.files[debName]
			req := &Request{Op: OpInstall, RequestKey: "task-1-server-b", FileName: debName, Sums: r.sums, Note: r.note}
			peer := Peer{UID: serviceUID, PID: 5}
			c.setup(e, &r, req, &content, &peer)
			f, _ := e.open(content)
			resp := e.h.Handle(context.Background(), peer, req, f)
			mustCode(t, resp, c.code)
			if e.run.installCalls() != 0 {
				t.Fatalf("a refused request installed: %q", e.run.commands())
			}
			if _, ok := e.h.readRecord("task-1-server-b"); ok {
				t.Fatal("a refused request left a record")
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

func TestNoFileOrNotRegular(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	req := &Request{Op: OpInstall, RequestKey: "task-1-server-b", FileName: debName, Sums: r.sums, Note: r.note}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, nil), CodeRequest)
	d, err := os.Open(e.dir) // a directory is not a package
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, d), CodeFile)
	empty, _ := os.CreateTemp(e.dir, "empty")
	defer empty.Close()
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, empty), CodeFile)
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
	mustCode(t, e.install(r, debName, "task-1-server-b", r.files[debName]), CodeNoteSignature)
	// a release signed by the second key is accepted
	r2 := e.release(second, r.files)
	mustCode(t, e.install(r2, debName, "task-2-server-b", r2.files[debName]), CodeOK)
}

func TestTwoSignaturesOverlap(t *testing.T) {
	// During an overlap a release carries the signatures of both keys; a server that trusts either one accepts it, and a server that trusts both too.
	e := newEnv(t)
	second := testPriv(2)
	r := e.goodRelease()
	extra, _ := release.Sign(second, r.sums)
	line2 := strings.SplitN(string(extra), "\n\n", 2)[1]
	note := append(append([]byte{}, r.note...), []byte(line2)...)
	r.note = note
	mustCode(t, e.install(r, debName, "task-1-server-b", r.files[debName]), CodeOK)
}

func TestRequestKeyIsIdempotent(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	mustCode(t, e.install(r, debName, "task-12-server-b", r.files[debName]), CodeOK)
	calls := e.run.installCalls()
	// the service restarted and asks again with the same key: the answer is the stored one, nothing is installed again (the installed version is
	// the candidate now, which an ordinary request would refuse as not newer)
	resp := e.install(r, debName, "task-12-server-b", r.files[debName])
	mustCode(t, resp, CodeOK)
	if e.run.installCalls() != calls {
		t.Fatal("the same request installed twice")
	}
	// the same key for another file is refused
	r2 := e.release(e.signer, map[string][]byte{debName: []byte("other content"), "kingres_0.2.0+pg19-1_amd64.deb": []byte("x")})
	mustCode(t, e.install(r2, debName, "task-12-server-b", r2.files[debName]), CodeRequestKey)
}

func TestInterruptedRequest(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	// a helper that died in the middle left a record "running"
	sum := sha256.Sum256(r.files[debName])
	if err := e.h.writeRecord(Record{Key: "task-9-server-c", File: debName, SHA256: hex.EncodeToString(sum[:]), State: "running", Started: "2026-12-01T09:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	resp := e.install(r, debName, "task-9-server-c", r.files[debName])
	mustCode(t, resp, CodeInterrupted)
	if e.run.installCalls() != 0 {
		t.Fatal("installed on top of an interrupted run")
	}
	if rec, _ := e.h.readRecord("task-9-server-c"); rec.State != "interrupted" {
		t.Fatalf("record %+v", rec)
	}
}

func TestInstallFailureIsRecordedAndMayBeRetried(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	e.run.failOn = "install"
	resp := e.install(r, debName, "task-3-server-b", r.files[debName])
	mustCode(t, resp, CodeInstall)
	if !strings.Contains(resp.Output, "error processing package") {
		t.Fatalf("no excerpt: %+v", resp)
	}
	if rec, _ := e.h.readRecord("task-3-server-b"); rec.State != "failed" {
		t.Fatalf("record %+v", rec)
	}
	// the cause is fixed; the same request runs again
	e.run.failOn = ""
	mustCode(t, e.install(r, debName, "task-3-server-b", r.files[debName]), CodeOK)
}

func TestPostcheckCatchesAnInstallThatDidNotTakeEffect(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	// the package manager reports success and changes nothing
	e.h = New(Config{StateDir: e.cfg.StateDir, Keys: e.keys, Mgr: noopInstall{Dpkg{R: e.run}}, ExpectedUID: e.cfg.ExpectedUID, Lock: e.cfg.Lock, FreeBytes: e.cfg.FreeBytes, Audit: e.audit, Now: e.cfg.Now})
	mustCode(t, e.install(r, debName, "task-4-server-b", r.files[debName]), CodePostcheck)
}

type noopInstall struct{ Dpkg }

func (noopInstall) Install(context.Context, string) ([]byte, error) { return nil, nil }

// The package manager installs the private copy, not the file that the caller still holds: a caller that changes its file after the checks gets nothing.
func TestFileChangedAfterVerificationIsNotInstalled(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	f, src := e.open(r.files[debName])
	e.run.onDescribe = func(string) {
		// the caller rewrites its file while the helper works
		if err := os.WriteFile(src, []byte("malicious replacement"), 0o600); err != nil {
			t.Error(err)
		}
	}
	var installedSum [32]byte
	e.run.onInstall = func(path string) {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Error(err)
		}
		installedSum = sha256.Sum256(b)
	}
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpInstall, RequestKey: "task-5-server-b", FileName: debName, Sums: r.sums, Note: r.note}, f)
	mustCode(t, resp, CodeOK)
	if installedSum != sha256.Sum256(r.files[debName]) {
		t.Fatal("what was installed is not the file that was verified")
	}
}

func TestStatus(t *testing.T) {
	e := newEnv(t)
	resp := e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, nil)
	mustCode(t, resp, CodeOK)
	if resp.Helper != "test" || !strings.Contains(resp.Installed, "0.1.0-1 pg18") || len(resp.Keys) != 1 || resp.Keys[0].Fingerprint != fpOf(t, e.signer) || resp.Keys[0].Retired {
		t.Fatalf("%+v", resp)
	}
	// status of a request that does not exist, and a status from the wrong user
	resp = e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, RequestKey: "task-77-server-b"}, nil)
	if resp.State != "unknown" {
		t.Fatalf("%+v", resp)
	}
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: 0}, &Request{Op: OpStatus}, nil), CodePeer)
	// a status that carries a file or a name is not a status
	f, _ := e.open([]byte("zzzz"))
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus}, f), CodeRequest)
	mustCode(t, e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpStatus, FileName: debName}, nil), CodeRequest)
}

func TestKeyAddAndRetireThroughTheHelper(t *testing.T) {
	e := newEnv(t)
	next := testPriv(3)
	nextKey, _ := ParseKeyString(vkey(next))
	endorse, err := SignEndorsement(e.signer, nextKey)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	peer := Peer{UID: serviceUID}
	// without an endorsement the key is refused, and the answer says that root adds it on the server
	resp := e.h.Handle(ctx, peer, &Request{Op: OpKeyAdd, Key: vkey(next), Endorsement: []byte("nothing")}, nil)
	mustCode(t, resp, CodeKeyNoEndorse)
	if !strings.Contains(resp.Message, "by root") {
		t.Fatal(resp.Message)
	}
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyAdd, Key: vkey(next), Endorsement: endorse}, nil), CodeOK)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyAdd, Key: vkey(next), Endorsement: endorse}, nil), CodeKeyExists)
	// the new key verifies a release now
	r := e.release(next, map[string][]byte{debName: []byte("new key release")})
	mustCode(t, e.install(r, debName, "task-1-server-b", r.files[debName]), CodeOK)
	// retire the old key; retiring the last one is refused
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: fpOf(t, e.signer)}, nil), CodeOK)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: fpOf(t, next)}, nil), CodeLastKey)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: strings.Repeat("0", 64)}, nil), CodeKeyUnknown)
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: "xyz"}, nil), CodeRequest)
	// the key operations are refused for another user and when another request runs
	mustCode(t, e.h.Handle(ctx, Peer{UID: 0}, &Request{Op: OpKeyRetire, Fingerprint: fpOf(t, next)}, nil), CodePeer)
	e.locked = true
	mustCode(t, e.h.Handle(ctx, peer, &Request{Op: OpKeyRetire, Fingerprint: fpOf(t, next)}, nil), CodeBusy)
}

func TestAuditLineHoldsNoSecretsAndIsOneLinePerRequest(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	// text that tries to forge a log line is made harmless
	req := &Request{Op: "run\n{\"code\":\"ok\"}", RequestKey: "x\ny", FileName: "a\nb"}
	e.h.Handle(context.Background(), Peer{UID: serviceUID}, req, nil)
	e.install(r, debName, "task-1-server-b", r.files[debName])
	for _, l := range strings.Split(strings.TrimSpace(e.audit.String()), "\n") {
		if !strings.HasPrefix(l, "{") || !strings.HasSuffix(l, "}") || strings.Contains(l, vkey(e.signer)) {
			t.Fatalf("bad audit line %q", l)
		}
	}
	if strings.Count(e.audit.String(), "\n") != 3 { // refused (1) + start and end of the install (2)
		t.Fatalf("audit: %q", e.audit.String())
	}
}

func TestRPM(t *testing.T) {
	e := newEnv(t)
	e.run.rpmInstalled = "kingres-pg18 0.1.0 1.el9\n"
	e.run.describe = "kingres-pg18 0.2.0 1.el9 x86_64"
	e.cfg.Mgr = RPM{R: e.run}
	e.h = New(*e.cfg)
	name := "kingres-pg18-0.2.0-1.el9.x86_64.rpm"
	r := e.release(e.signer, map[string][]byte{name: []byte("rpm bytes"), "kingres-pg18-0.2.0-1.fc45.x86_64.rpm": []byte("fedora rpm")})
	// the release of another distribution is refused
	mustCode(t, e.install(r, "kingres-pg18-0.2.0-1.fc45.x86_64.rpm", "task-1-server-b", r.files["kingres-pg18-0.2.0-1.fc45.x86_64.rpm"]), CodePlatform)
	resp := e.install(r, name, "task-2-server-b", r.files[name])
	mustCode(t, resp, CodeOK)
	var upgradeCmd []string
	for _, c := range e.run.calls {
		for _, a := range c {
			if a == "--upgrade" {
				upgradeCmd = c
			}
		}
	}
	if len(upgradeCmd) != 3 || upgradeCmd[0] != "/usr/bin/rpm" || upgradeCmd[1] != "--upgrade" || filepath.Base(upgradeCmd[2]) != name {
		t.Fatalf("the install command is %q", upgradeCmd)
	}
	// a deb name is refused on an RPM system
	mustCode(t, e.install(r, debName, "task-3-server-b", []byte("x")), CodeName)
}

func TestHashOfTheCopyIsWhatIsChecked(t *testing.T) {
	// CopyHash judges what it copied, and refuses more than the limit
	var w bytes.Buffer
	sum, n, err := CopyHash(&w, strings.NewReader("abcdef"), 6)
	if err != nil || n != 6 || sum != sha256.Sum256([]byte("abcdef")) || w.String() != "abcdef" {
		t.Fatal(sum, n, err)
	}
	if _, _, err := CopyHash(io.Discard, strings.NewReader("abcdefg"), 6); !errors.Is(err, ErrFileTooLarge) {
		t.Fatal(err)
	}
}
