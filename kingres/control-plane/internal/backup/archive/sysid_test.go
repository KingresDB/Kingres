// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package archive

import (
	"bytes"
	"context"
	"encoding/binary"
	"strconv"
	"strings"
	"testing"
)

// walPage is the start of a segment as PostgreSQL writes it: the long page header of the first page.
func walPage(sysid uint64) []byte {
	b := make([]byte, 8192)
	ne := binary.NativeEndian
	ne.PutUint16(b[0:], 0xD118)
	ne.PutUint16(b[2:], 0x0006)
	ne.PutUint32(b[4:], 1)
	ne.PutUint64(b[8:], 0x1000000)
	ne.PutUint64(b[24:], sysid)
	ne.PutUint32(b[32:], 16<<20)
	ne.PutUint32(b[36:], 8192)
	return b
}

func TestPushRefusesTheSegmentOfAnotherDatabaseSystem(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	own, err := strconv.ParseUint(lin.SystemIdentifier, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	push := func(name string, content []byte) int {
		return r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, t.TempDir(), name, content)})
	}
	for _, name := range []string{seg1, seg1 + ".partial"} {
		if code := push(name, walPage(own+1)); code != 1 {
			t.Fatalf("a foreign %s: exit %d", name, code)
		}
		if has, err := r.archive().Has(ctx, name, ""); err != nil || has {
			t.Fatalf("a foreign %s was written: %v %v", name, has, err)
		}
		if code := push(name, walPage(own)); code != 0 {
			t.Fatalf("an own %s: exit %d: %s", name, code, r.stderr.String())
		}
	}
	if !strings.Contains(r.stderr.String(), "was written by the database system") {
		t.Fatalf("no reason: %s", r.stderr.String())
	}
	// files that name no writer pass: history, backup label and a file that is not a WAL page
	for name, content := range map[string][]byte{"00000002.history": []byte("1\t0/3000000\tx\n"), seg1 + ".00000028.backup": []byte("START WAL LOCATION\n"),
		"000000010000000000000002": segment(3)} {
		if code := push(name, content); code != 0 {
			t.Fatalf("%s: exit %d: %s", name, code, r.stderr.String())
		}
	}
}

func TestCheckArchiveListsForeignObjectsAndAConflictSaysWhy(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	own, _ := strconv.ParseUint(lin.SystemIdentifier, 10, 64)
	var out bytes.Buffer
	r.h.Stdout = &out
	check := func() int { out.Reset(); return r.h.Main(ctx, []string{"check-archive", "--instance", "1"}) }
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, t.TempDir(), seg1, walPage(own))}); code != 0 {
		t.Fatal(code, r.stderr.String())
	}
	if code := check(); code != 0 {
		t.Fatalf("clean: %d %s", code, out.String())
	}
	// a release up to 0.5.6 let another system write here
	const next = "000000010000000000000002"
	if _, err := r.archive().Push(ctx, writeSeg(t, t.TempDir(), next, walPage(own+5)), next); err != nil {
		t.Fatal(err)
	}
	if code := check(); code != 3 || !strings.Contains(out.String(), next+".gz  written by "+strconv.FormatUint(own+5, 10)) {
		t.Fatalf("%d %s", code, out.String())
	}
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, t.TempDir(), next, walPage(own))}); code != 1 {
		t.Fatal("a conflict must fail")
	}
	if c := ReadConflict(r.dataDir, 1); !strings.Contains(c, "foreign to this lineage") {
		t.Fatalf("conflict note %q", c)
	}
	const third = "000000010000000000000003"
	if code := r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, t.TempDir(), third, walPage(own))}); code != 0 || ReadConflict(r.dataDir, 1) != "" {
		t.Fatalf("%d %q", code, ReadConflict(r.dataDir, 1))
	}
}

// What a refused push says about the object in its way.
func TestAConflictSaysWhoWroteTheObject(t *testing.T) {
	r := newRig(t, StateActive)
	ctx := context.Background()
	own, _ := strconv.ParseUint(lin.SystemIdentifier, 10, 64)
	push := func(name string, content []byte) int {
		return r.h.Main(ctx, []string{"push", "--instance", "1", writeSeg(t, t.TempDir(), name, content)})
	}
	conflict := func(name string, first, second []byte, want string) {
		t.Helper()
		if first != nil && push(name, first) != 0 {
			t.Fatal(name, r.stderr.String())
		}
		if code := push(name, second); code != 1 {
			t.Fatalf("%s: exit %d", name, code)
		}
		if c := ReadConflict(r.dataDir, 1); !strings.Contains(c, want) {
			t.Fatalf("%s: the note %q, want %q", name, c, want)
		}
	}
	changed := walPage(own)
	changed = append(changed, 1)
	conflict(seg1, walPage(own), changed, "the same database system wrote both")
	conflict("00000002.history", []byte("1\t0/3000000\tx\n"), []byte("1\t0/4000000\tx\n"), "A history file names no writer")
	// an object that cannot be read as a WAL file is not called the file of this system, nor a foreign one
	const next = "000000010000000000000002"
	conflict(next, []byte("abc"), walPage(own), "it could not be read to tell which database system wrote it")
}
