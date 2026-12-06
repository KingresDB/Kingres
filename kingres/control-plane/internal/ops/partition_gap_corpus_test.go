// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The rule of the holes in the partitions ahead exists twice: here (the answer for a database whose kingres_timepart is older) and in SQL
// (kingres.timepart__first_gap and kingres.timepart__covered_until, kingres_timepart 0.5 and later; the number is a placeholder until the merge). One corpus
// of cases, in contrib/kingres_timepart/t/gap_corpus.json, keeps them equal: this test checks the stored answers against the Go rule, and the TAP test
// t/014_gap_corpus.pl of the extension checks them against the SQL functions, so a change of either rule fails one of the two until the other follows.
// KINGRES_WRITE_GAP_CORPUS=1 writes the corpus again (seeded, so the same file comes out), with the answers of the Go rule.

type gapCase struct {
	ID         int      `json:"id"`
	Partitions [][2]int `json:"partitions"`
	Extras     [][2]int `json:"extras"`
	After      int      `json:"after"`
	Before     int      `json:"before"`
	At         int      `json:"at"`
	Gap        *[2]int  `json:"gap"`
	Covered    *int     `json:"covered"`
}

var corpusBase = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func corpusTime(h int) time.Time { return corpusBase.Add(time.Duration(h) * time.Hour) }

func corpusHours(t time.Time) int { return int(t.Sub(corpusBase) / time.Hour) }

func corpusSpans(in [][2]int) []span {
	out := make([]span, 0, len(in))
	for _, s := range in {
		out = append(out, span{Lo: corpusTime(s[0]), Hi: corpusTime(s[1])})
	}
	return out
}

// answer applies the Go rule to a case.
func (c *gapCase) answer() {
	c.Gap, c.Covered = nil, nil
	all := append(corpusSpans(c.Partitions), corpusSpans(c.Extras)...)
	if g, ok := firstGap(all, corpusTime(c.After), corpusTime(c.Before)); ok {
		c.Gap = &[2]int{corpusHours(g.Lo), corpusHours(g.Hi)}
	}
	if end, ok := coveredUntil(corpusSpans(c.Partitions), corpusTime(c.At)); ok {
		h := corpusHours(end)
		c.Covered = &h
	}
}

// generate makes the cases: partitions that do not overlap, with and without holes, and ranges that stand for the partitions a run would create (they lie in
// the holes, as the cells of a plan do).
func generateGapCorpus() []gapCase {
	rng := rand.New(rand.NewSource(58))
	var out []gapCase
	for id := 1; id <= 300; id++ {
		c := gapCase{ID: id, Partitions: [][2]int{}, Extras: [][2]int{}}
		cur := rng.Intn(20)
		n := rng.Intn(7)
		var holes [][2]int
		for i := 0; i < n; i++ {
			if rng.Intn(3) == 0 {
				w := 1 + rng.Intn(15)
				holes = append(holes, [2]int{cur, cur + w})
				cur += w
			}
			w := 1 + rng.Intn(30)
			c.Partitions = append(c.Partitions, [2]int{cur, cur + w})
			cur += w
		}
		for _, h := range holes {
			switch rng.Intn(3) {
			case 0: // the cell fills the hole
				c.Extras = append(c.Extras, h)
			case 1: // the cell fills a part of it
				if h[1]-h[0] > 1 {
					c.Extras = append(c.Extras, [2]int{h[0], h[0] + 1 + rng.Intn(h[1]-h[0]-1)})
				}
			}
		}
		if rng.Intn(4) == 0 {
			// ranges after the last partition, with a space before them
			s := cur + rng.Intn(10)
			c.Extras = append(c.Extras, [2]int{s, s + 1 + rng.Intn(10)})
		}
		c.After = rng.Intn(cur + 10)
		c.Before = c.After + rng.Intn(80)
		c.At = rng.Intn(cur + 10)
		c.answer()
		out = append(out, c)
	}
	return out
}

func TestGapCorpus(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "contrib", "kingres_timepart", "t", "gap_corpus.json")
	if os.Getenv("KINGRES_WRITE_GAP_CORPUS") == "1" {
		b, err := json.MarshalIndent(generateGapCorpus(), "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("the corpus of the extension is not in this copy: %v", err)
	}
	var cases []gapCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	if len(cases) < 100 {
		t.Fatalf("the corpus has %d cases", len(cases))
	}
	var gaps, covers int
	for _, c := range cases {
		want := c
		want.answer()
		wb, _ := json.Marshal(want)
		gb, _ := json.Marshal(c)
		if string(wb) != string(gb) {
			t.Fatalf("case %d: the Go rule answers %s, the corpus says %s (write the corpus again with KINGRES_WRITE_GAP_CORPUS=1 and run t/014_gap_corpus.pl of kingres_timepart)", c.ID, wb, gb)
		}
		if c.Gap != nil {
			gaps++
		}
		if c.Covered != nil {
			covers++
		}
	}
	// the corpus is worth something only when it has both kinds of answers
	if gaps < 20 || covers < 20 || gaps == len(cases) || covers == len(cases) {
		t.Fatalf("the corpus is lopsided: %d gaps and %d covered of %d", gaps, covers, len(cases))
	}
}

func TestDefaultStateNames(t *testing.T) {
	for in, want := range map[string]string{"has_rows": "hasRows", "not_empty": "notEmpty", "empty": "empty", "clear": "clear", "none": "none", "unknown": "unknown", "x": "unknown"} {
		if got := defaultStateName(in); got != want {
			t.Errorf("defaultStateName(%q) = %q, want %q", in, got, want)
		}
	}
	if !defaultWorse("hasRows", "notEmpty") || !defaultWorse("notEmpty", "clear") || !defaultWorse("unknown", "clear") || defaultWorse("empty", "clear") {
		t.Error("the order of the states of a default partition is wrong")
	}
	b := int64(8192)
	k := "2026-03-12 09:00:00+00"
	if d := *defaultDetail("rd_default", "hasRows", &b, &k, nil); d == "" || !strings.Contains(d, "2026-03-12 09:00:00+00") || !strings.Contains(d, "rd_default") {
		t.Errorf("detail %q", d)
	}
	f := "foreign"
	if d := *defaultDetail("rd_default", "notEmpty", nil, nil, &f); !strings.Contains(d, "foreign table") {
		t.Errorf("detail %q", d)
	}
	if ucFirst("the policy") != "The policy" || ucFirst("") != "" {
		t.Error("ucFirst")
	}
	for _, p := range []string{"default_partition_has_rows", "default_partition_not_empty", "gap_ahead"} {
		if healthProblems[p] == "" {
			t.Errorf("health problem %s is not named", p)
		}
	}
}
