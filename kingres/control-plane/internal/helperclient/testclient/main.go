// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command testclient is a command-line front of the client that kingresd's upgrade code uses (internal/helperclient), for the package tests of the upgrade helper
// (kingres/packaging/test/test-deb.sh and test-rpm.sh): the tests run it as the user kingres, as another user and as a member of the group kingres, against the socket
// of the real helper under its unit. It is not part of any package or image.
//
//	testclient [-socket PATH] status [-key REQUESTKEY]
//	testclient [-socket PATH] verify|check|install [-key REQUESTKEY] -sums FILE -note FILE PACKAGEFILE...
//	testclient [-socket PATH] hold SECONDS      connect, send the header of a frame that announces 200 bytes and wait (an instance of the helper that stays alive)
//
// The answer is printed as one line "ok=<bool> code=<code> message=<text>" followed by the JSON of the answer. The exit status is 0 for an answer with ok, 1 for a
// refusal of the helper and 2 for anything else (the connection, the arguments).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
)

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	global := flag.NewFlagSet("testclient", flag.ContinueOnError)
	socket := global.String("socket", helperclient.DefaultSocket, "the socket of the helper")
	if err := global.Parse(args); err != nil || global.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: testclient [-socket PATH] status|verify|check|install|hold ...")
		return 2
	}
	cmd, rest := global.Arg(0), global.Args()[1:]
	c := &helperclient.Client{Socket: *socket, Timeout: 40 * time.Minute, Server: "test"}
	ctx := context.Background()
	if cmd == "hold" {
		return hold(*socket, rest)
	}
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	key := fs.String("key", "", "request key")
	sums := fs.String("sums", "", "the sums file")
	note := fs.String("note", "", "the signed note of the sums")
	if err := fs.Parse(rest); err != nil {
		return 2
	}
	var resp *helperclient.Response
	var err error
	switch cmd {
	case "status":
		resp, err = c.Status(ctx, *key)
	case "verify", "check", "install":
		sumsB, e1 := os.ReadFile(*sums)
		noteB, e2 := os.ReadFile(*note)
		if e1 != nil || e2 != nil {
			fmt.Fprintln(os.Stderr, "testclient: cannot read the sums or the note:", errors.Join(e1, e2))
			return 2
		}
		var names []string
		var files []*os.File
		for _, p := range fs.Args() {
			f, e := os.Open(p)
			if e != nil {
				fmt.Fprintln(os.Stderr, "testclient:", e)
				return 2
			}
			defer f.Close()
			names = append(names, filepath.Base(p))
			files = append(files, f)
		}
		switch cmd {
		case "verify":
			resp, err = c.Verify(ctx, names, files, sumsB, noteB)
		case "check":
			resp, err = c.Check(ctx, names, files, sumsB, noteB)
		default:
			resp, err = c.Install(ctx, *key, names, files, sumsB, noteB)
		}
	default:
		fmt.Fprintln(os.Stderr, "testclient: unknown command", cmd)
		return 2
	}
	if resp == nil {
		fmt.Fprintln(os.Stderr, "testclient:", err)
		return 2
	}
	raw, _ := json.Marshal(resp)
	fmt.Printf("ok=%v code=%s message=%s\n%s\n", resp.OK, resp.Code, resp.Message, raw)
	if !resp.OK {
		return 1
	}
	return 0
}

func hold(socket string, args []string) int {
	secs := 10
	if len(args) == 1 {
		if n, err := strconv.Atoi(args[0]); err == nil {
			secs = n
		}
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		fmt.Fprintln(os.Stderr, "testclient:", err)
		return 2
	}
	defer conn.Close()
	if _, err := conn.Write([]byte{0, 0, 0, 200}); err != nil {
		fmt.Fprintln(os.Stderr, "testclient:", err)
		return 2
	}
	fmt.Println("held")
	time.Sleep(time.Duration(secs) * time.Second)
	return 0
}
