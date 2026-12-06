// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Command kingres-ots-run makes the recorded runs of the OpenTimestamps target
// against the public calendars and refreshes the table of real block headers of
// package ots. It is a release and test tool, not part of any package. The
// design is docs/design/ots-recorded-run-phase18.md.
//
//	kingres-ots-run submit  -dir DIR [-n 2]
//	kingres-ots-run upgrade -dir DIR
//	kingres-ots-run verify  -dir DIR [-table FILE ...]
//	kingres-ots-run headers -table FILE [-go FILE] [-record FILE] [-depth N] [-height N ...]
//
// Only random test digests leave the machine.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/otsrun"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ",") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: kingres-ots-run submit|upgrade|verify|headers ...")
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	dir := fs.String("dir", "", "the directory of the run")
	n := fs.Int("n", 2, "submit: how many digests")
	var tables, cals, srcs, heights list
	fs.Var(&tables, "table", "verify: a table of headers (repeatable); headers: the table to refresh")
	fs.Var(&cals, "calendar", "submit: a calendar URL (repeatable; default: the public OpenTimestamps calendars)")
	fs.Var(&srcs, "source", "a block explorer API base (repeatable; default: three public explorers)")
	fs.Var(&heights, "height", "headers: an extra height to add (repeatable)")
	goFile := fs.String("go", "", "headers: claims.go of package ots, to rewrite the table of checkpoints")
	record := fs.String("record", "", "headers: file for the record of what each source said")
	depth := fs.Uint64("depth", otsrun.DefaultDepth, "headers: blocks below the best block")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	o := otsrun.Options{Calendars: cals, Sources: srcs}
	switch args[0] {
	case "submit":
		if *dir == "" {
			return usage("-dir is required")
		}
		m, err := otsrun.Submit(ctx, *dir, *n, o)
		if err != nil {
			return fail(err)
		}
		for _, e := range m.Entries {
			fmt.Printf("%s digest %s state %s calendars %d\n", e.ID, e.Digest, e.State, len(e.Calendars))
		}
	case "upgrade":
		if *dir == "" {
			return usage("-dir is required")
		}
		m, err := otsrun.Upgrade(ctx, *dir, o)
		if err != nil {
			return fail(err)
		}
		for _, e := range m.Entries {
			fmt.Printf("%s state %s bitcoin heights %v\n", e.ID, e.State, e.Heights)
		}
	case "verify":
		if *dir == "" || len(tables) == 0 {
			return usage("-dir and at least one -table are required")
		}
		var all []otsrun.Header
		seen := map[uint64]string{}
		for _, t := range append(tables, filepath.Join(*dir, "headers.txt")) {
			b, err := os.ReadFile(t)
			if err != nil {
				if t == filepath.Join(*dir, "headers.txt") {
					continue
				}
				return fail(err)
			}
			hs, err := otsrun.ParseTable(string(b))
			if err != nil {
				return fail(fmt.Errorf("%s: %w", t, err))
			}
			for _, h := range hs {
				if id, ok := seen[h.Height]; ok {
					if id != h.ID {
						return fail(fmt.Errorf("two tables disagree about height %d", h.Height))
					}
					continue
				}
				seen[h.Height] = h.ID
				all = append(all, h)
			}
		}
		rs, err := otsrun.Verify(*dir, all)
		if err != nil {
			return fail(err)
		}
		bad, pending := 0, 0
		for _, r := range rs {
			fmt.Printf("%s %s\n", r.ID, r.Status)
			for _, l := range r.Lines {
				fmt.Printf("  %s\n", l)
			}
			switch r.Status {
			case "failed":
				bad++
			case "pending":
				pending++
			}
		}
		if bad > 0 {
			return 1
		}
		if pending > 0 {
			return 3
		}
	case "headers":
		if len(tables) != 1 {
			return usage("-table FILE (exactly one) is required")
		}
		raw, err := os.ReadFile(tables[0])
		if err != nil {
			return fail(err)
		}
		var extra []uint64
		for _, h := range heights {
			v, err := strconv.ParseUint(h, 10, 32)
			if err != nil {
				return usage("-height: " + err.Error())
			}
			extra = append(extra, v)
		}
		var ss []otsrun.Source
		list := srcs
		if len(list) == 0 {
			list = otsrun.DefaultSources
		}
		for _, b := range list {
			ss = append(ss, otsrun.Source{Base: b})
		}
		text, hs, rec, err := otsrun.Refresh(ctx, string(raw), ss, *depth, extra, time.Now())
		if err != nil {
			return fail(err)
		}
		if err := os.WriteFile(tables[0], []byte(text), 0o644); err != nil {
			return fail(err)
		}
		if *goFile != "" {
			src, err := os.ReadFile(*goFile)
			if err != nil {
				return fail(err)
			}
			out, err := otsrun.UpdateCheckpoints(string(src), hs)
			if err != nil {
				return fail(err)
			}
			if err := os.WriteFile(*goFile, []byte(out), 0o644); err != nil {
				return fail(err)
			}
		}
		if *record != "" {
			if err := otsrun.WriteRecord(*record, rec); err != nil {
				return fail(err)
			}
		}
		fmt.Printf("table %s: %d rows, added heights %v\n", tables[0], len(hs), rec.Added)
	default:
		return usage("unknown command " + args[0])
	}
	return 0
}

func usage(s string) int {
	fmt.Fprintln(os.Stderr, "kingres-ots-run:", s)
	return 2
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "kingres-ots-run:", err)
	return 1
}
