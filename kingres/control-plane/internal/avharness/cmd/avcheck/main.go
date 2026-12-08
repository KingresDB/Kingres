// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command avcheck checks a history file (JSON lines) written by the avharness and prints the report.
// Exit status 1 when the history has a violation, 2 on a usage or read error.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/avharness"
)

func main() {
	stale := flag.Bool("stale-as-info", false, "report stale and regressed reads as information")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: avcheck [-stale-as-info] history.jsonl")
		os.Exit(2)
	}
	f, err := os.Open(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	defer func() { _ = f.Close() }()
	ev, err := avharness.ReadHistory(f)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	r := avharness.Check(ev, avharness.Options{StaleAsInfo: *stale})
	fmt.Print(r)
	if !r.Valid() {
		os.Exit(1)
	}
}
