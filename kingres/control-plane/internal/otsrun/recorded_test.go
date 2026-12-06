// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package otsrun

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// recordedRuns are the recorded runs against the public calendars that are committed (phase 18, task 2). A run is
// never edited after its commit except by its own `upgrade`, whose events are appended.
var recordedRuns = []string{"ots-run-2026-12-06"}

func evidenceDir(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join("..", "..", "..", "docs", "evidence", name)
	if _, err := os.Stat(dir); err != nil {
		t.Skipf("the evidence directory is not here: %v", err)
	}
	return dir
}

func copyEvidence(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// TestRecordedRunStillVerifies verifies the committed evidence of every recorded run offline, with the product's
// code, against the table of the repository only: the headers the run itself cross-checked count only where
// header-sources.json backs them with two sources of distinct hosts (so the evidence cannot rot unnoticed, and
// the link between headers.txt and the sources is proved on every build). Nothing is fetched.
func TestRecordedRunStillVerifies(t *testing.T) {
	table, err := ParseTable(realTable(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range recordedRuns {
		dir := evidenceDir(t, name)
		own, bad, err := runHeaders(dir)
		if err != nil || len(bad) != 0 || len(own) == 0 {
			t.Fatalf("%s: headers.txt rows %d, not backed %v, %v", name, len(own), bad, err)
		}
		rs, err := Verify(dir, table)
		if err != nil || len(rs) == 0 {
			t.Fatalf("%s: %v", name, err)
		}
		for _, r := range rs {
			if r.Status != "verified" {
				t.Errorf("%s %s: status %q, want verified: %v", name, r.ID, r.Status, r.Lines)
			}
		}
	}
}

// TestRecordedRunRefusesAHeaderNoSourceBacks changes the evidence in the ways a forger would and demands that the
// run no longer verifies: a row of headers.txt with no sources, with one source, with two answers from one host,
// and a forged low-work header that two (invented) sources agree on.
func TestRecordedRunRefusesAHeaderNoSourceBacks(t *testing.T) {
	table, err := ParseTable(realTable(t))
	if err != nil {
		t.Fatal(err)
	}
	src := evidenceDir(t, recordedRuns[0])
	rows, _, err := runHeaders(src)
	if err != nil || len(rows) == 0 {
		t.Fatal(err)
	}
	h := rows[0]
	read := func(dir string) answersFile {
		var f answersFile
		b, err := os.ReadFile(filepath.Join(dir, "header-sources.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &f); err != nil {
			t.Fatal(err)
		}
		return f
	}
	write := func(dir string, f answersFile) {
		b, _ := json.Marshal(f)
		if err := os.WriteFile(filepath.Join(dir, "header-sources.json"), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mustFail := func(label, dir string) {
		t.Helper()
		rs, err := Verify(dir, table)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		for _, r := range rs {
			if r.Status == "verified" {
				t.Errorf("%s: %s verified", label, r.ID)
			}
		}
	}
	key := func() string { return strconv.FormatUint(h.Height, 10) }
	// no sources at all
	d := copyEvidence(t, src)
	f := read(d)
	f.Heights = map[string][]Answer{}
	write(d, f)
	mustFail("no sources", d)
	// one source only
	d = copyEvidence(t, src)
	f = read(d)
	f.Heights[key()] = f.Heights[key()][:1]
	write(d, f)
	mustFail("one source", d)
	// two answers from one host
	d = copyEvidence(t, src)
	f = read(d)
	a := f.Heights[key()][0]
	f.Heights[key()] = []Answer{a, {Source: strings.ToUpper(a.Source[:8]) + a.Source[8:], ID: a.ID, Header: a.Header}}
	write(d, f)
	mustFail("one host twice", d)
	// a source that says another header
	d = copyEvidence(t, src)
	f = read(d)
	f.Heights[key()][1].Header = strings.Repeat("00", 80)
	write(d, f)
	mustFail("a dissenting source", d)
	// a forged header of no work, hashing to its own id, "backed" by two invented sources
	d = copyEvidence(t, src)
	raw := append([]byte(nil), h.Raw...)
	raw[72], raw[73], raw[74], raw[75] = 0xff, 0xff, 0x00, 0x1d // bits 0x1d00ffff: difficulty 1
	forged := Header{Height: h.Height, ID: HeaderID(raw), Raw: raw}
	if err := os.WriteFile(filepath.Join(d, "headers.txt"), []byte(FormatTable([]Header{forged})), 0o644); err != nil {
		t.Fatal(err)
	}
	f = read(d)
	f.Heights[key()] = []Answer{
		{Source: "https://one.example/api", ID: forged.ID, Header: hex.EncodeToString(raw)},
		{Source: "https://two.example/api", ID: forged.ID, Header: hex.EncodeToString(raw)},
	}
	write(d, f)
	mustFail("a forged low-work header", d)
	// the untouched copy still verifies
	d = copyEvidence(t, src)
	rs, err := Verify(d, table)
	if err != nil || len(rs) == 0 || rs[0].Status != "verified" {
		t.Fatalf("the copy does not verify: %v %+v", err, rs)
	}
}
