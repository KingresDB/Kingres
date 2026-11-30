// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package helperclient

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeHelper listens on a Unix socket and reads requests as the helper does: the descriptors come with the first bytes, then the frame.
type fakeHelper struct {
	l     *net.UnixListener
	path  string
	reply func(req Request, contents []string) any
	seen  chan seenReq
}

type seenReq struct {
	req      Request
	contents []string
}

func newFakeHelper(t *testing.T, reply func(req Request, contents []string) any) *fakeHelper {
	dir, err := os.MkdirTemp("", "hc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := filepath.Join(dir, "h.sock")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: p, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	h := &fakeHelper{l: l, path: p, reply: reply, seen: make(chan seenReq, 8)}
	go h.serve()
	return h
}

func (h *fakeHelper) serve() {
	for {
		c, err := h.l.AcceptUnix()
		if err != nil {
			return
		}
		go h.one(c)
	}
}

func (h *fakeHelper) one(c *net.UnixConn) {
	defer c.Close()
	buf := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(4*MaxFiles))
	n, oobn, _, _, err := c.ReadMsgUnix(buf, oob)
	if err != nil || n < 4 {
		return
	}
	var files []*os.File
	if msgs, err := syscall.ParseSocketControlMessage(oob[:oobn]); err == nil {
		for i := range msgs {
			if fds, err := syscall.ParseUnixRights(&msgs[i]); err == nil {
				for _, fd := range fds {
					files = append(files, os.NewFile(uintptr(fd), "f"))
				}
			}
		}
	}
	size := int(binary.BigEndian.Uint32(buf[:4]))
	body := make([]byte, size)
	have := copy(body, buf[4:n])
	if have < size {
		if _, err := io.ReadFull(c, body[have:]); err != nil {
			return
		}
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil {
		return
	}
	var contents []string
	for _, f := range files {
		b, _ := io.ReadAll(f)
		f.Close()
		contents = append(contents, string(b))
	}
	h.seen <- seenReq{req, contents}
	out, _ := json.Marshal(h.reply(req, contents))
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(out)))
	_, _ = c.Write(append(head[:], out...))
}

func tmpFile(t *testing.T, content string) *os.File {
	f, err := os.CreateTemp(t.TempDir(), "f")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestInstallSendsTheFilesAsDescriptorsAndTheFrame(t *testing.T) {
	h := newFakeHelper(t, func(Request, []string) any {
		return Response{OK: true, Code: "ok", Message: "installed", State: "done", SignedBy: []string{"ab"}}
	})
	c := &Client{Socket: h.path, Server: "10.0.0.1", Timeout: 5 * time.Second}
	names := []string{"kingres_0.3.0+pg18-1_amd64.deb", "kingres-jit_0.3.0+pg18-1_amd64.deb"}
	resp, err := c.Install(context.Background(), "upgrade-1-s0-10.0.0.1", names, []*os.File{tmpFile(t, "main bytes"), tmpFile(t, "jit bytes")}, []byte("sums\n"), []byte("note\n"))
	if err != nil || resp.State != "done" || resp.SignedBy[0] != "ab" {
		t.Fatalf("%+v %v", resp, err)
	}
	got := <-h.seen
	if got.req.Op != OpInstall || got.req.RequestKey != "upgrade-1-s0-10.0.0.1" || strings.Join(got.req.Files, ",") != strings.Join(names, ",") || string(got.req.Sums) != "sums\n" || string(got.req.Note) != "note\n" {
		t.Errorf("%+v", got.req)
	}
	if strings.Join(got.contents, "|") != "main bytes|jit bytes" {
		t.Errorf("the descriptors came in another order or with other bytes: %v", got.contents)
	}
}

func TestStatusAndAVerifyAreRequestsOfTheirOwn(t *testing.T) {
	h := newFakeHelper(t, func(r Request, _ []string) any {
		if r.Op == OpStatus {
			return Response{OK: true, Code: "ok", State: "running", Helper: "0.2.0"}
		}
		return Response{OK: true, Code: "ok"}
	})
	c := &Client{Socket: h.path, Timeout: 5 * time.Second}
	st, err := c.Status(context.Background(), "upgrade-1-s0-x")
	if err != nil || st.State != "running" || st.Helper != "0.2.0" {
		t.Fatalf("%+v %v", st, err)
	}
	if got := <-h.seen; got.req.Op != OpStatus || got.req.RequestKey != "upgrade-1-s0-x" || len(got.contents) != 0 {
		t.Errorf("%+v", got)
	}
	if _, err := c.Verify(context.Background(), []string{"a"}, []*os.File{tmpFile(t, "x")}, []byte("s"), []byte("n")); err != nil {
		t.Fatal(err)
	}
	if got := <-h.seen; got.req.Op != OpVerify || got.req.RequestKey != "" {
		t.Errorf("%+v", got.req)
	}
}

func TestARefusalIsAnErrorWithTheCode(t *testing.T) {
	h := newFakeHelper(t, func(Request, []string) any {
		return Response{OK: false, Code: CodeBusy, Message: "another request copies"}
	})
	c := &Client{Socket: h.path, Server: "s7", Timeout: 5 * time.Second}
	resp, err := c.Verify(context.Background(), nil, nil, []byte("s"), []byte("n"))
	var he *Error
	if !errors.As(err, &he) || he.Code != CodeBusy || he.Server != "s7" || resp == nil || resp.OK {
		t.Fatalf("%+v %v", resp, err)
	}
}

func TestTransportFailures(t *testing.T) {
	c := &Client{Socket: filepath.Join(t.TempDir(), "none.sock"), Timeout: time.Second}
	if _, err := c.Status(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("no socket: %v", err)
	}
	// a helper that never answers: the call ends at the timeout
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(t.TempDir(), "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.AcceptUnix()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	start := time.Now()
	c2 := &Client{Socket: l.Addr().String(), Timeout: 300 * time.Millisecond}
	if _, err := c2.Status(context.Background(), ""); err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("a silent helper: %v after %v", err, time.Since(start))
	}
	// a cancelled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c2.Status(ctx, ""); err == nil {
		t.Error("a cancelled context")
	}
	// an answer that is not JSON, and one with a length that is not valid
	bad := newFakeHelper(t, func(Request, []string) any { return "not an object" })
	if _, err := (&Client{Socket: bad.path, Timeout: 2 * time.Second}).Status(context.Background(), ""); err == nil {
		t.Error("an answer that is not a response")
	}
}

func TestRequestLimits(t *testing.T) {
	c := &Client{Socket: "/nonexistent", Timeout: time.Second}
	if _, err := c.Do(context.Background(), Request{Op: OpVerify, Files: []string{"a"}}, nil); err == nil || strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("a name without a descriptor: %v", err)
	}
	big := Request{Op: OpVerify, Sums: make([]byte, MaxFrame)}
	if _, err := c.Do(context.Background(), big, nil); err == nil || strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("a frame above the limit: %v", err)
	}
	names := make([]string, MaxFiles+1)
	files := make([]*os.File, MaxFiles+1)
	if _, err := c.Do(context.Background(), Request{Op: OpVerify, Files: names}, files); err == nil || strings.Contains(err.Error(), "cannot be reached") {
		t.Errorf("ten descriptors: %v", err)
	}
}
