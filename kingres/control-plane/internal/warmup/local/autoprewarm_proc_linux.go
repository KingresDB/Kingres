// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build linux

package local

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

type linuxProcs struct{}

func osProcTable() ProcTable { return linuxProcs{} }

func (linuxProcs) UID() int { return os.Getuid() }

// Postmaster reads the first line of postmaster.pid and checks that the process is the postmaster of this data directory: it is alive, its
// working directory is the data directory (the postmaster changes into it) and its name is postgres.
func (linuxProcs) Postmaster(dataDir string) (int, error) {
	f, err := os.Open(filepath.Join(dataDir, "postmaster.pid"))
	if err != nil {
		return 0, errors.New("no postmaster.pid")
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, errors.New("postmaster.pid is empty")
	}
	pid, err := strconv.Atoi(strings.TrimSpace(sc.Text()))
	if err != nil || pid <= 1 {
		return 0, errors.New("postmaster.pid has no pid")
	}
	cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	if err != nil {
		return 0, errors.New("the process of postmaster.pid is not alive")
	}
	want, err1 := filepath.EvalSymlinks(dataDir)
	got, err2 := filepath.EvalSymlinks(cwd)
	if err1 != nil || err2 != nil || want != got {
		return 0, errors.New("the process of postmaster.pid does not belong to this data directory")
	}
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	name := strings.TrimSpace(string(comm))
	if err != nil || !strings.HasPrefix(name, "postgres") && !strings.HasPrefix(name, "postmaster") {
		return 0, errors.New("the process of postmaster.pid is not a postmaster")
	}
	return pid, nil
}

// readProc reads one process as /proc shows it.
func readProc(pid int) (Proc, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return Proc{}, err
	}
	// pid (comm) state ppid ...: the name may hold spaces and brackets, so the fields start after the last ")".
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return Proc{}, errors.New("bad stat")
	}
	f := strings.Fields(string(b)[i+1:])
	if len(f) < 2 {
		return Proc{}, errors.New("bad stat")
	}
	ppid, err := strconv.Atoi(f[1])
	if err != nil {
		return Proc{}, err
	}
	p := Proc{PID: pid, PPID: ppid}
	cmd, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return Proc{}, err
	}
	p.Title = strings.TrimSpace(strings.ReplaceAll(strings.TrimRight(string(cmd), "\x00"), "\x00", " "))
	fi, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
	if err != nil {
		return Proc{}, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		p.UID = int(st.Uid)
	}
	return p, nil
}

func (linuxProcs) Children(pid int) ([]Proc, error) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var out []Proc
	for _, e := range ents {
		n, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if p, err := readProc(n); err == nil && p.PPID == pid {
			out = append(out, p)
		}
	}
	return out, nil
}

type pidfd struct {
	fd  int
	pid int
}

// Pin opens a pidfd on the process (pidfd_open, Linux 5.3).
func (linuxProcs) Pin(pid int) (Pinned, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, err
	}
	return &pidfd{fd: fd, pid: pid}, nil
}

// Info reads /proc and then asks the handle whether its process is still there: while the process of the handle exists, its pid cannot belong to
// another, so what was read is the pinned process. A process that ended meanwhile fails the call.
func (h *pidfd) Info() (Proc, error) {
	p, err := readProc(h.pid)
	if err != nil {
		return Proc{}, err
	}
	if err := unix.PidfdSendSignal(h.fd, 0, nil, 0); err != nil {
		return Proc{}, err
	}
	return p, nil
}

func (h *pidfd) Terminate() error { return unix.PidfdSendSignal(h.fd, unix.SIGTERM, nil, 0) }

// Gone is true when the handle is readable: the process has ended.
func (h *pidfd) Gone() bool {
	fds := []unix.PollFd{{Fd: int32(h.fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, 0)
	return err == nil && n > 0 && fds[0].Revents&unix.POLLIN != 0
}

func (h *pidfd) Close() { _ = unix.Close(h.fd) }
