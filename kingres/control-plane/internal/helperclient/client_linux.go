// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package helperclient

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"syscall"
	"time"
)

// exchange writes one frame with the descriptors in its first message and reads one frame back.
func (c *Client) exchange(ctx context.Context, body []byte, files []*os.File) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.socket())
	if err != nil {
		return nil, fmt.Errorf("the upgrade helper cannot be reached at %s: %w", c.socket(), err)
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		conn.Close()
		return nil, errors.New("the helper socket is not a Unix socket")
	}
	defer uc.Close()
	// the deadline first, then the function that moves it to the past when the context ends: the other order lets the late SetDeadline undo the early one
	if dl, ok := ctx.Deadline(); ok {
		_ = uc.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = uc.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	frame := make([]byte, 4, 4+len(body))
	binary.BigEndian.PutUint32(frame, uint32(len(body)))
	frame = append(frame, body...)
	var oob []byte
	if len(files) > 0 {
		fds := make([]int, len(files))
		for i, f := range files {
			fds[i] = int(f.Fd())
		}
		oob = syscall.UnixRights(fds...)
	}
	n, _, err := uc.WriteMsgUnix(frame, oob, nil)
	runtime.KeepAlive(files) // Fd() does not keep the file; the descriptors must be open until the message is sent
	if err != nil {
		return nil, fmt.Errorf("writing the request: %w", err)
	}
	for n < len(frame) {
		m, err := uc.Write(frame[n:])
		if err != nil {
			return nil, fmt.Errorf("writing the request: %w", err)
		}
		n += m
	}
	var head [4]byte
	if _, err := io.ReadFull(uc, head[:]); err != nil {
		return nil, fmt.Errorf("the helper gave no answer: %w", ctxErr(ctx, err))
	}
	size := binary.BigEndian.Uint32(head[:])
	if size == 0 || size > MaxFrame {
		return nil, errors.New("the answer of the helper has a length that is not valid")
	}
	out := make([]byte, size)
	if _, err := io.ReadFull(uc, out); err != nil {
		return nil, fmt.Errorf("the answer of the helper is cut short: %w", ctxErr(ctx, err))
	}
	return out, nil
}

func ctxErr(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}
