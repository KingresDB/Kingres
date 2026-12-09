// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/avharness"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/chaos"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func readAv(t *testing.T, name string) []avharness.Event {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name+".avh"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ev, err := avharness.ReadHistory(f)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func convert(t *testing.T, name string) *chaos.History {
	t.Helper()
	h, err := FromAvEvents(readAv(t, name), ConvertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// withQuiescence adds what a real run's Settle adds, so that the coverage check of the checker is satisfied.
func withQuiescence(h *chaos.History) *chaos.History {
	h.Obs = append(h.Obs, chaos.MakeObs(chaos.ObsQuiescence, 9000, chaos.QuiescenceObs{Reached: true}))
	return h
}

func TestGolden(t *testing.T) {
	for _, name := range []string{"clean", "info", "lost", "dup"} {
		t.Run(name, func(t *testing.T) {
			b, err := MarshalHistory(convert(t, name))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", name+".chaos.jsonl")
			if *update {
				if err := os.WriteFile(path, b, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), b) {
				t.Fatalf("converted history differs from %s:\n%s", path, b)
			}
			// the golden file is a valid chaos history
			if _, err := chaos.ReadHistory(bytes.NewReader(b)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func kinds(t *testing.T, h *chaos.History) []string {
	t.Helper()
	res, err := chaos.Check(withQuiescence(h), chaos.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return res.Kinds()
}

func TestVerdicts(t *testing.T) {
	cases := []struct {
		name string
		want []string
	}{
		{"clean", nil},
		{"info", nil},
		{"lost", []string{"C3/lost_write"}},
		{"dup", []string{"C3/duplicate", "C3/phantom"}},
	}
	for _, c := range cases {
		got := kinds(t, convert(t, c.name))
		if !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("%s: kinds %v, want %v", c.name, got, c.want)
		}
	}
}

// The same file is judged by avcheck's own checker: the lost write is LOST_WRITE there too.
func TestAgreesWithAvcheck(t *testing.T) {
	for name, want := range map[string]string{"lost": "LOST_WRITE", "dup": "DUPLICATE_VALUE", "clean": ""} {
		rep := avharness.Check(readAv(t, name), avharness.Options{})
		var got []string
		for _, v := range rep.Violations {
			if v.Violation {
				got = append(got, v.Kind)
			}
		}
		has := strings.Contains(strings.Join(got, " "), want)
		if want != "" && !has {
			t.Errorf("%s: avcheck kinds %v, want %s", name, got, want)
		}
		if want == "" && len(got) > 0 {
			t.Errorf("%s: avcheck reported %v on a clean history", name, got)
		}
	}
}

func TestConversionRules(t *testing.T) {
	h := convert(t, "info")
	var infos int
	for _, o := range h.Ops {
		if o.Type == chaos.Info {
			infos++
		}
	}
	if infos != 2 {
		t.Fatalf("an info write and a write with no completion are two info operations, got %d", infos)
	}
	c := convert(t, "clean")
	for _, o := range c.Ops {
		if o.Op == "insert" && o.Value == 3 {
			t.Fatal("the write of transaction 3 was retired and must not be expected in the final state")
		}
	}
	var nem int
	for _, o := range c.Obs {
		if o.Kind == ObsNemesis {
			nem++
		}
	}
	if nem != 2 {
		t.Fatalf("two nemesis lines became %d observations", nem)
	}
}

func TestMalformed(t *testing.T) {
	_, err := FromAvEvents([]avharness.Event{{Type: "bogus"}}, ConvertOptions{})
	if err == nil {
		t.Fatal("an unknown event type is refused")
	}
	_, err = FromAvEvents([]avharness.Event{{Process: 1, Type: avharness.Invoke, F: avharness.FWrite}, {Process: 1, Type: avharness.OK, F: avharness.FRead}}, ConvertOptions{})
	if err == nil {
		t.Fatal("a completion of another operation is refused")
	}
	// a final read that failed leaves the observation out: the checker says so
	h, err := FromAvEvents([]avharness.Event{
		{Process: 1, Type: avharness.Invoke, F: avharness.FWrite, Tx: 1}, {Process: 1, TimeNS: 5, Type: avharness.OK, F: avharness.FWrite, Tx: 1},
		{Process: 2, Type: avharness.Invoke, F: avharness.FFinalRead}, {Process: 2, TimeNS: 9, Type: avharness.Fail, F: avharness.FFinalRead}}, ConvertOptions{})
	if err != nil {
		t.Fatal(err)
	}
	res, _ := chaos.Check(withQuiescence(h), chaos.Config{})
	if !strings.Contains(strings.Join(res.Kinds(), " "), "missing_observation") {
		t.Fatalf("a failed final read must be reported as a missing observation, got %v", res.Kinds())
	}
}
