// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package upgrade

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"
)

// The wire (ADR 0038). One connection is one request and one answer. Each is a 4 byte big endian length and then that many bytes of JSON. The
// request carries the package file as one SCM_RIGHTS file descriptor in the same message as the first bytes. Nothing else is read.
const (
	// MaxFrame is the largest request: the signed sums and their notes in base64 (the main pair and at most MaxMoreSums more; the parts of a release are a few kilobytes each) and the fields.
	MaxFrame = 256 << 10
	// ReadTimeout bounds the time to receive a request.
	ReadTimeout = 30 * time.Second
	// FirstByteTimeout is how long a connection may stay silent before its first byte: a peer that connects and sends nothing holds a slot for this
	// long and no longer (review M6).
	FirstByteTimeout = 3 * time.Second
	// maxFDs is the most descriptors that come with a request: one for each file of the largest set.
	maxFDs = MaxRequestFiles
)

// listenFD is the descriptor that systemd passes (LISTEN_FDS=1); for a socket unit with Accept=yes it is the connection.
const listenFD = 3

// ConnFromSystemd returns the connection that systemd passed, after checking that the descriptor was meant for this process.
func ConnFromSystemd() (*net.UnixConn, error) {
	if pid, err := strconv.Atoi(os.Getenv("LISTEN_PID")); err != nil || pid != os.Getpid() {
		return nil, errors.New("LISTEN_PID is not this process: the helper is started by its socket unit and by nothing else")
	}
	if os.Getenv("LISTEN_FDS") != "1" {
		return nil, errors.New("LISTEN_FDS is not 1")
	}
	syscall.CloseOnExec(listenFD)
	f := os.NewFile(listenFD, "connection")
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("the descriptor is not a Unix socket")
	}
	return uc, nil
}

// PeerOf reads the credentials of the process on the other end of the socket, as the kernel recorded them when the connection was made.
func PeerOf(c *net.UnixConn) (Peer, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return Peer{}, err
	}
	if cerr != nil {
		return Peer{}, cerr
	}
	return Peer{UID: int(cred.Uid), PID: int(cred.Pid)}, nil
}

// ReadRequest reads one frame and the descriptors that came with it. Every descriptor is closed when the request is refused, and more than MaxSetFiles is a
// refusal. The files are in the order they were sent.
func ReadRequest(c *net.UnixConn) (*Request, []*os.File, error) {
	_ = c.SetReadDeadline(time.Now().Add(FirstByteTimeout))
	buf := make([]byte, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(4*maxFDs))
	n, oobn, flags, _, err := c.ReadMsgUnix(buf, oob)
	var files []*os.File
	if oobn > 0 {
		if msgs, perr := syscall.ParseSocketControlMessage(oob[:oobn]); perr == nil {
			for i := range msgs {
				if fds, ferr := syscall.ParseUnixRights(&msgs[i]); ferr == nil {
					for _, fd := range fds {
						syscall.CloseOnExec(fd)
						files = append(files, os.NewFile(uintptr(fd), "package"))
					}
				}
			}
		}
	}
	closeAll := func() {
		for _, f := range files {
			f.Close()
		}
	}
	if err != nil && n == 0 {
		closeAll()
		return nil, nil, fmt.Errorf("the request could not be read: %w", err)
	}
	if flags&syscall.MSG_CTRUNC != 0 || len(files) > maxFDs {
		closeAll()
		return nil, nil, errors.New("more file descriptors than a set can have came with the request")
	}
	_ = c.SetReadDeadline(time.Now().Add(ReadTimeout))
	if n < 4 {
		closeAll()
		return nil, nil, errors.New("the request is shorter than its length field")
	}
	size := int(binary.BigEndian.Uint32(buf[:4]))
	if size == 0 || size > MaxFrame {
		closeAll()
		return nil, nil, errors.New("the request is empty or larger than the limit")
	}
	body := make([]byte, size)
	have := copy(body, buf[4:n])
	if have < size {
		if _, err := io.ReadFull(c, body[have:]); err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("the request is cut short: %w", err)
		}
	}
	req, err := DecodeRequest(body)
	if err != nil {
		closeAll()
		return nil, nil, err
	}
	return req, files, nil
}

// WriteResponse writes the answer. A caller that went away (the service restarted during the install) is not an error of the helper.
func WriteResponse(c *net.UnixConn, r *Response) {
	b, _ := json.Marshal(r)
	var head [4]byte
	binary.BigEndian.PutUint32(head[:], uint32(len(b)))
	_ = c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, _ = c.Write(append(head[:], b...))
}

// ServeConn handles the one request of a connection.
func (h *Helper) ServeConn(ctx context.Context, c *net.UnixConn) {
	defer c.Close()
	peer, err := PeerOf(c)
	if err != nil {
		WriteResponse(c, refuse(CodePeer, "the caller cannot be identified"))
		return
	}
	req, files, err := ReadRequest(c)
	if err != nil {
		resp := refuse(CodeRequest, "the request is not well formed")
		if skip, n := h.limited("unreadable"); !skip {
			h.audit(auditLine{Time: h.c.Now().UTC().Format(time.RFC3339), Op: "unreadable", PeerUID: peer.UID, PeerPID: peer.PID, Code: resp.Code, Message: cleanLine(err.Error()), Suppressed: n})
		}
		WriteResponse(c, resp)
		return
	}
	defer func() {
		for _, f := range files {
			f.Close()
		}
	}()
	WriteResponse(c, h.Handle(ctx, peer, req, files))
}
