// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-cdc-launcher plays the part of the socket unit kingres-cdc.socket inside a container (phase 25,
// design section 13, decision P25-15).  It runs as root for the life of the container and only starts runners: for
// each connection to its socket it forks a child that drops to the user kingres-cdc with no capability and
// no_new_privs, sets the limits of the unit, makes the connection the child's standard input and output and
// executes the runner's launcher script.  kingresd starts and stops a runner exactly as with systemd: by connecting
// and by closing the connection.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"strconv"
	"sync"
	"syscall"
)

func main() {
	sock := flag.String("socket", "/run/kingres-cdc/runner.sock", "the socket to listen on")
	group := flag.String("socket-group", "kingres", "the group that may connect")
	runnerUser := flag.String("user", "kingres-cdc", "the user the runner runs as")
	script := flag.String("runner", "/opt/kingres-cdc/bin/kingres-cdc-runner", "the runner's launcher script")
	setpriv := flag.String("setpriv", "setpriv", "setpriv of util-linux")
	prlimit := flag.String("prlimit", "prlimit", "prlimit of util-linux")
	noPriv := flag.Bool("test-no-drop", false, "test only: do not drop privileges (a launcher not run as root)")
	maxChildren := flag.Int("max-runners", 32, "the most runners at once; a connection above it is closed at once (the unit has TasksMax and MemoryMax for this, the container has not)")
	flag.Parse()

	if err := os.MkdirAll("/run/kingres-cdc", 0o755); err != nil && !os.IsExist(err) {
		log.Fatalf("socket directory: %v", err)
	}
	_ = os.Remove(*sock)
	ln, err := net.Listen("unix", *sock)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	g, err := user.LookupGroup(*group)
	if err != nil {
		log.Fatalf("group %s: %v", *group, err)
	}
	gid, _ := strconv.Atoi(g.Gid)
	if err := os.Chown(*sock, 0, gid); err != nil && !*noPriv {
		log.Fatalf("chown socket: %v", err)
	}
	if err := os.Chmod(*sock, 0o660); err != nil {
		log.Fatalf("chmod socket: %v", err)
	}
	// The runner's files are private to it: the umask is applied here, after the socket has its own mode, and the children inherit it (L5: UMASK=0077 was only
	// an environment variable that nothing read).
	syscall.Umask(0o077)
	u, err := user.Lookup(*runnerUser)
	if err != nil {
		log.Fatalf("user %s: %v", *runnerUser, err)
	}

	var mu sync.Mutex
	children := map[int]*exec.Cmd{}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		mu.Lock()
		for _, c := range children {
			_ = syscall.Kill(-c.Process.Pid, syscall.SIGTERM)
		}
		mu.Unlock()
		_ = ln.Close()
		_ = os.Remove(*sock)
		os.Exit(0)
	}()

	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("accept: %v", err)
			return
		}
		mu.Lock()
		full := len(children) >= *maxChildren
		mu.Unlock()
		if full {
			log.Printf("too many runners (%d): connection refused", *maxChildren)
			_ = c.Close()
			continue
		}
		uc := c.(*net.UnixConn)
		f, err := uc.File()
		_ = uc.Close()
		if err != nil {
			log.Printf("connection file: %v", err)
			continue
		}
		args := []string{}
		if !*noPriv {
			args = append(args, *prlimit, "--nofile=8192", "--core=0", "--nproc=4096", "--",
				*setpriv, "--reuid", u.Uid, "--regid", u.Gid, "--clear-groups",
				"--no-new-privs", "--inh-caps=-all", "--bounding-set=-all", "--")
		}
		args = append(args, *script)
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin = f
		cmd.Stdout = f
		cmd.Stderr = os.Stderr
		cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "STATE_DIRECTORY=/var/lib/kingres-cdc/state", "KINGRES_CDC_PEER_USER=kingres"}
		if os.Getenv("KINGRES_CDC_TEST_PLAINTEXT") == "1" { // test containers only: a source without TLS
			cmd.Env = append(cmd.Env, "KINGRES_CDC_TEST_PLAINTEXT=1")
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			log.Printf("start runner: %v", err)
			_ = f.Close()
			continue
		}
		_ = f.Close() // the child has the connection; closing ours lets the end of the connection reach it
		mu.Lock()
		children[cmd.Process.Pid] = cmd
		mu.Unlock()
		go func(pid int, cmd *exec.Cmd) {
			err := cmd.Wait() // reaps the child
			mu.Lock()
			delete(children, pid)
			mu.Unlock()
			fmt.Fprintf(os.Stderr, "kingres-cdc-launcher: runner %d ended: %v\n", pid, err)
		}(cmd.Process.Pid, cmd)
	}
}
