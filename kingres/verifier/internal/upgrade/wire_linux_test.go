// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package upgrade

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"github.com/KingresDB/Kingres/kingres/verifier/internal/testdir"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// serve starts a listener in the test's directory and handles one connection at a time with h, as the socket unit does.
func serve(t *testing.T, h *Helper) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "helper.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			go h.ServeConn(context.Background(), c)
		}
	}()
	return sock
}

// call sends one raw frame with the given descriptors in the same message and reads the answer.
func call(t *testing.T, sock string, frame []byte, files ...*os.File) *Response {
	t.Helper()
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var fds []int
	for _, f := range files {
		fds = append(fds, int(f.Fd()))
	}
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	if _, _, err := c.WriteMsgUnix(frame, oob, nil); err != nil {
		t.Fatal(err)
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint32(head[:]))
	if _, err := io.ReadFull(c, body); err != nil {
		t.Fatal(err)
	}
	var r Response
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	return &r
}

func frameOf(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...)
}

func wireEnv(t *testing.T, uid int) (*env, string) {
	e := newEnv(t)
	e.cfg.ExpectedUID = func() (int, error) { return uid, nil }
	e.h = New(*e.cfg)
	return e, serve(t, e.h)
}

func TestWireVerifyWithDescriptor(t *testing.T) {
	e, sock := wireEnv(t, os.Getuid())
	r := e.goodRelease()
	f := e.open(r.files[debName])
	resp := call(t, sock, frameOf(t, Request{Op: OpVerify, Files: []string{debName}, Sums: r.sums, Note: r.note}), f)
	mustCode(t, resp, CodeOK)
	// the same, with a file that is not the listed one
	f2 := e.open([]byte("another file"))
	mustCode(t, call(t, sock, frameOf(t, Request{Op: OpVerify, Files: []string{debName}, Sums: r.sums, Note: r.note}), f2), CodeHash)
}

func TestWireStatusWithoutDescriptor(t *testing.T) {
	_, sock := wireEnv(t, os.Getuid())
	resp := call(t, sock, frameOf(t, Request{Op: OpStatus}))
	mustCode(t, resp, CodeOK)
}

func TestWireRefusesAnotherUser(t *testing.T) {
	_, sock := wireEnv(t, os.Getuid()+1) // the service user is somebody else: this test process is "another user"
	mustCode(t, call(t, sock, frameOf(t, Request{Op: OpStatus})), CodePeer)
}

func TestWireRefusesBadFrames(t *testing.T) {
	e, sock := wireEnv(t, os.Getuid())
	// an unknown field
	mustCode(t, call(t, sock, frameOf(t, map[string]any{"op": "status", "path": "/etc/shadow"})), CodeRequest)
	// two values in one frame
	b := []byte(`{"op":"status"}{"op":"status"}`)
	mustCode(t, call(t, sock, append(binary.BigEndian.AppendUint32(nil, uint32(len(b))), b...)), CodeRequest)
	// a length above the limit
	mustCode(t, call(t, sock, binary.BigEndian.AppendUint32(nil, MaxFrame+1)), CodeRequest)
	// a length of zero
	mustCode(t, call(t, sock, binary.BigEndian.AppendUint32(nil, 0)), CodeRequest)
	// not JSON
	junk := []byte("hello")
	mustCode(t, call(t, sock, append(binary.BigEndian.AppendUint32(nil, uint32(len(junk))), junk...)), CodeRequest)
	// two descriptors
	f1 := e.open([]byte("one one"))
	f2 := e.open([]byte("two two"))
	mustCode(t, call(t, sock, frameOf(t, Request{Op: OpStatus}), f1, f2), CodeRequest)
	// a descriptor on a request that takes none
	mustCode(t, call(t, sock, frameOf(t, Request{Op: OpStatus}), f1), CodeRequest)
	if e.run.installCalls() != 0 {
		t.Fatal("installed")
	}
}

func TestWireInstallEndToEnd(t *testing.T) {
	e, sock := wireEnv(t, os.Getuid())
	r := e.goodRelease()
	f := e.open(r.files[debName])
	resp := call(t, sock, frameOf(t, Request{Op: OpInstall, RequestKey: "task-1-server-b", Files: []string{debName}, Sums: r.sums, Note: r.note}), f)
	mustCode(t, resp, CodeOK)
	if e.run.installCalls() != 1 {
		t.Fatal(e.run.commands())
	}
	// the service came back after its restart and asks what became of the request
	st := call(t, sock, frameOf(t, Request{Op: OpStatus, RequestKey: "task-1-server-b"}))
	if st.State != "done" {
		t.Fatalf("%+v", st)
	}
}

func TestPeerOfReturnsTheCallersCredentials(t *testing.T) {
	a, b := socketPair(t)
	defer a.Close()
	defer b.Close()
	p, err := PeerOf(a)
	if err != nil || p.UID != os.Getuid() || p.PID != os.Getpid() {
		t.Fatalf("%+v %v", p, err)
	}
}

func socketPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "pair")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		return c.(*net.UnixConn)
	}
	return mk(fds[0]), mk(fds[1])
}

func TestConnFromSystemdWantsItsOwnEnvironment(t *testing.T) {
	t.Setenv("LISTEN_PID", "1")
	t.Setenv("LISTEN_FDS", "1")
	if _, err := ConnFromSystemd(); err == nil {
		t.Fatal("a descriptor meant for another process was used")
	}
	t.Setenv("LISTEN_PID", "")
	if _, err := ConnFromSystemd(); err == nil {
		t.Fatal("no LISTEN_PID was accepted")
	}
}

func TestOwnerRootOnly(t *testing.T) {
	fi, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		// a directory made by this user is not owned by root
		if err := OwnerRootOnly(fi); err == nil {
			t.Fatal("a directory of another user was accepted")
		}
	}
	fi, err = os.Stat("/etc/passwd")
	if err != nil {
		t.Skip(err)
	}
	if err := OwnerRootOnly(fi); err != nil {
		t.Fatalf("/etc/passwd: %v", err)
	}
}

func TestLockDirIsExclusive(t *testing.T) {
	dir := testdir.New(t)
	unlock, err := LockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockDir(dir); !errors.Is(err, ErrBusy) {
		t.Fatalf("err %v", err)
	}
	unlock()
	unlock2, err := LockDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock2()
	if n, err := FreeBytes(dir); err != nil || n == 0 {
		t.Fatal(n, err)
	}
}

// A named pipe or a pipe is not a package: reading it would block for ever. It is refused from its mode, before anything is read.
func TestPipeIsNotAPackage(t *testing.T) {
	e := newEnv(t)
	r := e.goodRelease()
	rd, wr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	defer wr.Close()
	done := make(chan *Response, 1)
	go func() {
		done <- e.h.Handle(context.Background(), Peer{UID: serviceUID}, &Request{Op: OpVerify, Files: []string{debName}, Sums: r.sums, Note: r.note}, []*os.File{rd})
	}()
	select {
	case resp := <-done:
		mustCode(t, resp, CodeFile)
	case <-time.After(5 * time.Second):
		t.Fatal("the helper blocked on a pipe")
	}
}

// A set of two files comes as two descriptors in one message.
func TestWireVerifyOfASet(t *testing.T) {
	e, sock := wireEnv(t, os.Getuid())
	e.run.pkgs["kingres-plpython"] = "0.1.0+pg18-1"
	r := e.goodRelease()
	f1, f2 := e.open(r.files[debName]), e.open(r.files[plpythonName])
	resp := call(t, sock, frameOf(t, Request{Op: OpVerify, Files: []string{debName, plpythonName}, Sums: r.sums, Note: r.note}), f1, f2)
	mustCode(t, resp, CodeOK)
	// the descriptors are in the order of the names: swapped, the hashes do not match
	f1, f2 = e.open(r.files[debName]), e.open(r.files[plpythonName])
	mustCode(t, call(t, sock, frameOf(t, Request{Op: OpVerify, Files: []string{debName, plpythonName}, Sums: r.sums, Note: r.note}), f2, f1), CodeHash)
}

// A peer that connects and sends nothing holds a slot for the first-byte timeout and no longer (review M6).
func TestWireSilentPeerIsDroppedQuickly(t *testing.T) {
	_, sock := wireEnv(t, os.Getuid())
	c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 1)
	_, _ = c.Read(buf) // the answer to a request that never came, or the end of the connection
	if d := time.Since(start); d < FirstByteTimeout-500*time.Millisecond || d > FirstByteTimeout+3*time.Second {
		t.Fatalf("the silent connection lasted %v", d)
	}
}

// The sums of a release of 0.5.0 and later come in parts: the part of the packages and the part of the manifest go over the socket in one request, for a verify and for an install.
func TestWireTakesTheFurtherPartsOfARelease(t *testing.T) {
	e, sock := wireEnv(t, os.Getuid())
	r := e.goodRelease()
	other := e.release(e.signer, map[string][]byte{"kingres_0.2.0+pg19-1_amd64.deb": []byte("the package of the other major")})
	pkgs := e.release(e.signer, map[string][]byte{debName: r.files[debName]})
	req := Request{Op: OpVerify, Files: []string{debName}, Sums: other.sums, Note: other.note, More: []SignedSums{{Sums: pkgs.sums, Note: pkgs.note}}}
	mustCode(t, call(t, sock, frameOf(t, req), e.open(r.files[debName])), CodeOK)
	req.Op, req.RequestKey = OpInstall, "task-1-server-b"
	mustCode(t, call(t, sock, frameOf(t, req), e.open(r.files[debName])), CodeOK)
	if e.run.installCalls() != 1 {
		t.Fatal(e.run.commands())
	}
}
