// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-cdc-launcher plays the part of the socket unit kingres-cdc.socket inside a container (phase 25,
// design section 13, decision P25-15; change data capture on Kubernetes, design cdc-kubernetes.md section 3).
//
// Two modes.  The first, used by the image variant kingres:<version>-pgNN-cdc, runs as root for the life of the container
// and only starts runners: for each connection to its socket it forks a child that drops to the user kingres-cdc with no
// capability and no_new_privs, sets the limits of the unit, makes the connection the child's standard input and output and
// executes the runner's launcher script.  The second, -no-drop, is the sidecar of a Kubernetes pod (image
// kingres/cdc-runner): the container already runs as its own non-root user with no capability, so the launcher starts the
// runner as itself and needs neither setpriv nor prlimit.  In both modes kingresd starts and stops a runner exactly as with
// systemd: by connecting and by closing the connection.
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
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// version is set at build time (-ldflags "-X main.version=...").  protocol is the version of the socket protocol of the
// runner (phase 25 section 4); it changes only when the frames do.
var version = "dev"

const protocol = 1

type config struct {
	socket      string
	group       string
	runnerUser  string
	script      string
	setpriv     string
	prlimit     string
	noDrop      bool
	maxChildren int
	state       string
	peerUser    string
	report      string
}

// runnerEnv is the whole environment of a runner: nothing of the launcher's own environment is passed on except the
// settings named here (a secret in the container's environment never reaches the JVM).
func runnerEnv(c config, getenv func(string) string) []string {
	env := []string{
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin",
		"STATE_DIRECTORY=" + c.state,
		"KINGRES_CDC_PEER_USER=" + c.peerUser,
		"KINGRES_CDC_MAX_RUNNERS=" + strconv.Itoa(c.maxChildren),
	}
	if getenv("KINGRES_CDC_TEST_PLAINTEXT") == "1" { // test containers only: a source without TLS
		env = append(env, "KINGRES_CDC_TEST_PLAINTEXT=1")
	}
	for _, k := range []string{"KINGRES_CDC_ROOT", "KINGRES_CDC_CONF", "KINGRES_CDC_HEAP_MB"} { // the runner's own launcher script reads these
		if v := getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// runnerArgs is the command line of a runner: with a drop, prlimit and setpriv in front of the script; without it, the script alone.
func runnerArgs(c config, uid, gid string) []string {
	var args []string
	if !c.noDrop {
		args = append(args, c.prlimit, "--nofile=8192", "--core=0", "--nproc=4096", "--",
			c.setpriv, "--reuid", uid, "--regid", gid, "--clear-groups",
			"--no-new-privs", "--inh-caps=-all", "--bounding-set=-all", "--")
	}
	return append(args, c.script)
}

func main() {
	var c config
	flag.StringVar(&c.socket, "socket", "/run/kingres-cdc/runner.sock", "the socket to listen on")
	flag.StringVar(&c.group, "socket-group", "kingres", "the group that may connect")
	flag.StringVar(&c.runnerUser, "user", "kingres-cdc", "the user the runner runs as (not used with -no-drop)")
	flag.StringVar(&c.script, "runner", "/opt/kingres-cdc/bin/kingres-cdc-runner", "the runner's launcher script")
	flag.StringVar(&c.setpriv, "setpriv", "setpriv", "setpriv of util-linux")
	flag.StringVar(&c.prlimit, "prlimit", "prlimit", "prlimit of util-linux")
	flag.BoolVar(&c.noDrop, "no-drop", false, "the container already runs as the runner's own non-root user: start the runner as this user, without setpriv and prlimit (the pod's cgroup limits the runners)")
	testNoDrop := flag.Bool("test-no-drop", false, "the old name of -no-drop")
	flag.IntVar(&c.maxChildren, "max-runners", 32, "the most runners at once; a connection above it is closed at once (the unit has TasksMax and MemoryMax for this, the container has not)")
	flag.StringVar(&c.state, "state", "/var/lib/kingres-cdc/state", "the runner's state directory (a cache)")
	flag.StringVar(&c.peerUser, "peer-user", "kingres", "the user whose connections the runner accepts (KINGRES_CDC_PEER_USER)")
	flag.StringVar(&c.report, "report", "", "the file of the sidecar report that kingresd reads (default: report.json beside the socket with -no-drop; \"off\" writes none)")
	showVersion := flag.Bool("version", false, "print the version and the protocol and exit (the image check of the operator runs this)")
	flag.Parse()
	c.noDrop = c.noDrop || *testNoDrop

	if *showVersion {
		fmt.Printf("kingres-cdc-launcher %s protocol %d\n", version, protocol)
		return
	}
	if c.maxChildren < 1 {
		log.Fatalf("-max-runners must be at least 1")
	}

	dir := socketDir(c.socket)
	if err := os.MkdirAll(dir, 0o755); err != nil && !os.IsExist(err) {
		log.Fatalf("socket directory: %v", err)
	}
	_ = os.Remove(c.socket)
	ln, err := net.Listen("unix", c.socket)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	g, err := user.LookupGroup(c.group)
	if err != nil {
		log.Fatalf("group %s: %v", c.group, err)
	}
	gid, _ := strconv.Atoi(g.Gid)
	// As root the socket is root:group.  Without a drop the launcher is not root: it may give the socket to a group it is a member of (the
	// pod's fsGroup), and when it may not, the setgid directory of the volume has already given the file that group.
	if c.noDrop {
		if err := os.Chown(c.socket, -1, gid); err != nil {
			log.Printf("socket group %s not set (the directory's group stays): %v", c.group, err)
		}
	} else if err := os.Chown(c.socket, 0, gid); err != nil {
		log.Fatalf("chown socket: %v", err)
	}
	if err := os.Chmod(c.socket, 0o660); err != nil {
		log.Fatalf("chmod socket: %v", err)
	}
	// The runner's files are private to it: the umask is applied here, after the socket has its own mode, and the children inherit it (L5: UMASK=0077 was only
	// an environment variable that nothing read).
	syscall.Umask(0o077)
	uid, rgid := "", ""
	if !c.noDrop {
		u, err := user.Lookup(c.runnerUser)
		if err != nil {
			log.Fatalf("user %s: %v", c.runnerUser, err)
		}
		uid, rgid = u.Uid, u.Gid
	}

	var mu sync.Mutex
	children := map[int]*exec.Cmd{}
	hl := newHealth(nil)
	publish := func() {}
	reportPath := c.report
	if reportPath == "" && c.noDrop {
		reportPath = filepath.Join(dir, "report.json")
	}
	if reportPath != "" && reportPath != "off" {
		pl := defaultPlaces()
		count := func() int { mu.Lock(); defer mu.Unlock(); return len(children) }
		publish = func() {
			rep := buildReport(pl, c.maxChildren, count())
			n, last, at := hl.snapshot()
			rep.RunnerFailures = n
			if n > 0 {
				rep.LastRunnerExit = last
				if !at.IsZero() {
					rep.LastRunnerExitAt = at.UTC().Format(time.RFC3339)
				}
			}
			if err := writeReport(reportPath, rep); err != nil {
				log.Printf("report: %v", err)
			}
		}
		publish()
		go func() {
			for range time.Tick(reportEvery) {
				publish()
			}
		}()
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		mu.Lock()
		for _, ch := range children {
			_ = syscall.Kill(-ch.Process.Pid, syscall.SIGTERM)
		}
		mu.Unlock()
		_ = ln.Close()
		_ = os.Remove(c.socket)
		if reportPath != "" && reportPath != "off" {
			_ = os.Remove(reportPath)
		}
		os.Exit(0)
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			// The launcher does not end for an error of accept (only a signal ends it): it waits and tries again.
			log.Printf("accept: %v", err)
			time.Sleep(backoffStart)
			continue
		}
		if ok, wait := hl.allow(); !ok {
			log.Printf("runner refused for %v after %d failures", wait.Round(time.Second), func() int { n, _, _ := hl.snapshot(); return n }())
			_ = conn.Close()
			continue
		}
		mu.Lock()
		full := len(children) >= c.maxChildren
		mu.Unlock()
		if full {
			log.Printf("too many runners (%d): connection refused", c.maxChildren)
			_ = conn.Close()
			continue
		}
		uc := conn.(*net.UnixConn)
		f, err := uc.File()
		_ = uc.Close()
		if err != nil {
			log.Printf("connection file: %v", err)
			continue
		}
		args := runnerArgs(c, uid, rgid)
		cmd := exec.Command(args[0], args[1:]...)
		cmd.Stdin = f
		cmd.Stdout = f
		cmd.Stderr = os.Stderr
		cmd.Env = runnerEnv(c, os.Getenv)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			log.Printf("start runner: %v", err)
			hl.ended(0, err)
			_ = f.Close()
			continue
		}
		_ = f.Close() // the child has the connection; closing ours lets the end of the connection reach it
		started := time.Now()
		mu.Lock()
		children[cmd.Process.Pid] = cmd
		mu.Unlock()
		go func(pid int, cmd *exec.Cmd) {
			err := cmd.Wait() // reaps the child
			mu.Lock()
			delete(children, pid)
			mu.Unlock()
			hl.ended(time.Since(started), err)
			publish()
			fmt.Fprintf(os.Stderr, "kingres-cdc-launcher: runner %d ended: %v\n", pid, err)
		}(cmd.Process.Pid, cmd)
	}
}

// socketDir is the directory of a socket path; it is made when it is missing (the image makes it, an emptyDir exists already).
func socketDir(p string) string {
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			if i == 0 {
				return "/"
			}
			return p[:i]
		}
	}
	return "."
}
