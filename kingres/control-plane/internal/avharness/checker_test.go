// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avharness

import (
	"bytes"
	"strings"
	"testing"
)

// hist builds histories by hand: the order of the calls is the order of the events.
type hist struct{ r *Recorder }

func newHist() *hist { return &hist{r: NewRecorder(nil)} }

func (h *hist) invoke(p int, f string, tx int64, rows ...Row) {
	h.r.Add(Event{Process: p, Type: Invoke, F: f, Tx: tx, Rows: rows})
}

func (h *hist) invokeRead(p int, f string, lo int64) {
	h.r.Add(Event{Process: p, Type: Invoke, F: f, Lo: lo})
}

func (h *hist) done(p int, typ, f string, seen ...Seen) {
	h.r.Add(Event{Process: p, Type: typ, F: f, Seen: seen})
}

// write is invoke and ok of a write with nothing in between.
func (h *hist) write(p int, tx int64, typ string, rows ...Row) {
	h.invoke(p, FWrite, tx, rows...)
	h.done(p, typ, FWrite)
}

func (h *hist) check(opt Options) *Report { return Check(h.r.Events(), opt) }

// rows of a transaction with one row at each of the given groups; keys are tx*10+group.
func rowsAt(tx int64, groups ...int) []Row {
	var out []Row
	for _, g := range groups {
		out = append(out, Row{K: tx*10 + int64(g), G: g})
	}
	return out
}

func seenKeys(tx int64, groups ...int) Seen {
	s := Seen{Tx: tx}
	for _, g := range groups {
		s.Keys = append(s.Keys, tx*10+int64(g))
	}
	return s
}

func want(t *testing.T, r *Report, kind string, n int) {
	t.Helper()
	if got := r.Count(kind); got != n {
		t.Errorf("%s: %d findings, want %d\n%s", kind, got, n, r)
	}
}

func TestCleanHistoryHasNoFinding(t *testing.T) {
	h := newHist()
	h.write(0, 1, OK, rowsAt(1, 0, 1)...)
	h.write(1, 2, OK, rowsAt(2, 1, 2)...)
	h.invokeRead(2, FRead, 1)
	h.done(2, OK, FRead, seenKeys(1, 0, 1), seenKeys(2, 1, 2))
	h.invokeRead(3, FFinalRead, 0)
	h.done(3, OK, FFinalRead, seenKeys(1, 0, 1), seenKeys(2, 1, 2))
	r := h.check(Options{})
	if !r.Valid() || len(r.Counts) != 0 {
		t.Fatalf("a clean history must have no finding:\n%s", r)
	}
	if r.Stats.WritesOK != 2 || r.Stats.MultiGroupWritesOK != 2 || r.Stats.ReadsOK != 1 || r.Stats.FinalReads != 1 {
		t.Errorf("stats %+v", r.Stats)
	}
}

// The seeded fracture of the negative control: a transaction of three groups, one read that sees two of them while
// the commit is still being made visible group by group.
func TestSeededFractureIsDetected(t *testing.T) {
	h := newHist()
	h.invoke(0, FWrite, 7, rowsAt(7, 0, 1, 2)...)
	h.invokeRead(1, FRead, 1)
	h.done(1, OK, FRead, seenKeys(7, 0, 2)) // group 1 not yet
	h.done(0, OK, FWrite)
	r := h.check(Options{})
	if r.Valid() {
		t.Fatalf("the fracture was not detected:\n%s", r)
	}
	want(t, r, KFractured, 1)
	if r.Stats.ReadsWithFracture != 1 || r.Stats.FracturedTxs != 1 || r.Stats.FractureRate != 1 {
		t.Errorf("stats %+v", r.Stats)
	}
	if d := r.Violations[0].Detail; !strings.Contains(d, "transaction 7") || !strings.Contains(d, "[0 2]") || !strings.Contains(d, "[1]") {
		t.Errorf("the detail does not name the groups: %s", d)
	}
	if len(r.Violations) != 1 {
		t.Errorf("only the fracture is a violation: %v", r.Violations)
	}
}

func TestFractureInAnyDirectionAndOfAFinishedWrite(t *testing.T) {
	for name, vis := range map[string][]int{"first group only": {0}, "last group only": {2}, "two of three": {1, 2}} {
		h := newHist()
		h.write(0, 5, OK, rowsAt(5, 0, 1, 2)...)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, seenKeys(5, vis...))
		r := h.check(Options{})
		want(t, r, KFractured, 1)
		// the write was acknowledged before the read began, so the same read also missed rows of an acknowledged write: not a stale
		// read (it saw part of it), the fracture is the finding
		want(t, r, KStale, 0)
		if r.Valid() {
			t.Errorf("%s: valid", name)
		}
	}
}

func TestFractureOfADeleteIsNamed(t *testing.T) {
	h := newHist()
	h.write(0, 5, OK, rowsAt(5, 0, 1)...)
	h.invoke(1, FRetire, 5, rowsAt(5, 0, 1)...)
	h.invokeRead(2, FRead, 1)
	h.done(2, OK, FRead, seenKeys(5, 1)) // the delete is visible at group 0 and not at group 1
	h.done(1, OK, FRetire)
	r := h.check(Options{})
	want(t, r, KFractured, 1)
	if !strings.Contains(r.Violations[0].Detail, "retire") {
		t.Errorf("the finding does not mention the retire: %s", r.Violations[0].Detail)
	}
}

func TestTornGroupAndCompleteTransactionAreDistinguished(t *testing.T) {
	h := newHist()
	rows := []Row{{K: 1, G: 0}, {K: 2, G: 0}, {K: 3, G: 1}}
	h.write(0, 1, OK, rows...)
	h.invokeRead(1, FRead, 1)
	h.done(1, OK, FRead, Seen{Tx: 1, Keys: []int64{1, 3}}) // group 0 has one of two rows
	r := h.check(Options{})
	want(t, r, KTornGroup, 1)
	want(t, r, KFractured, 0)
}

func TestClassicChecks(t *testing.T) {
	t.Run("aborted read", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, Fail, rowsAt(1, 0, 1)...)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, seenKeys(1, 0, 1))
		want(t, h.check(Options{}), KAborted, 1)
	})
	t.Run("unknown transaction and unknown key", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, seenKeys(1, 0, 1), Seen{Tx: 99, Keys: []int64{990}}, Seen{Tx: 1, Keys: []int64{424242}})
		want(t, h.check(Options{}), KUnknown, 2)
	})
	t.Run("future read", func(t *testing.T) {
		h := newHist()
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, seenKeys(1, 0))
		h.write(0, 1, OK, rowsAt(1, 0)...)
		want(t, h.check(Options{}), KFuture, 1)
	})
	t.Run("duplicate key in one read", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, Seen{Tx: 1, Keys: []int64{10, 10, 11}})
		want(t, h.check(Options{}), KDuplicate, 1)
	})
	t.Run("duplicate key under two transactions", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, Row{K: 5, G: 0})
		h.write(0, 2, OK, Row{K: 5, G: 0})
		r := h.check(Options{})
		want(t, r, KHarness, 1)
	})
	t.Run("a value written twice is a harness error", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0)...)
		h.write(1, 1, OK, rowsAt(1, 0)...)
		want(t, h.check(Options{}), KHarness, 1)
	})
	t.Run("an indeterminate write that is seen is information", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, Info, rowsAt(1, 0, 1)...)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, seenKeys(1, 0, 1))
		r := h.check(Options{})
		want(t, r, KInDoubt, 1)
		if !r.Valid() {
			t.Errorf("not valid:\n%s", r)
		}
	})
}

func TestStaleRegressedAndResurrected(t *testing.T) {
	t.Run("stale read", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead) // nothing
		r := h.check(Options{})
		want(t, r, KStale, 1)
		if r.Valid() {
			t.Error("valid")
		}
		r = h.check(Options{StaleAsInfo: true})
		if !r.Valid() || r.Count(KStale) != 1 || len(r.Infos) != 1 {
			t.Errorf("StaleAsInfo: %s", r)
		}
	})
	t.Run("a read that overlaps the write may miss it", func(t *testing.T) {
		h := newHist()
		h.invokeRead(1, FRead, 1)
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.done(1, OK, FRead)
		if r := h.check(Options{}); !r.Valid() || len(r.Counts) != 0 {
			t.Errorf("%s", r)
		}
	})
	t.Run("regressed read", func(t *testing.T) {
		h := newHist()
		h.invoke(0, FWrite, 1, rowsAt(1, 0, 1)...)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, seenKeys(1, 0, 1)) // seen while the write is still open
		h.invokeRead(2, FRead, 1)
		h.done(2, OK, FRead) // later: gone, but the write was never acknowledged
		h.done(0, Info, FWrite)
		want(t, h.check(Options{}), KRegressed, 1)
	})
	t.Run("resurrected rows", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.write(0, 2, OK, rowsAt(2, 0, 1)...)
		h.invoke(0, FRetire, 1, rowsAt(1, 0, 1)...)
		h.done(0, OK, FRetire)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead, seenKeys(1, 0, 1), seenKeys(2, 0, 1))
		want(t, h.check(Options{}), KResurrected, 1)
	})
	t.Run("a retired transaction is not a lost or stale write", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.invoke(0, FRetire, 1, rowsAt(1, 0, 1)...)
		h.done(0, OK, FRetire)
		h.invokeRead(1, FRead, 1)
		h.done(1, OK, FRead)
		h.invokeRead(2, FFinalRead, 0)
		h.done(2, OK, FFinalRead)
		if r := h.check(Options{}); !r.Valid() || len(r.Counts) != 0 {
			t.Errorf("%s", r)
		}
	})
}

func TestFinalState(t *testing.T) {
	t.Run("lost write, whole and partial", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.write(0, 2, OK, rowsAt(2, 0, 1)...)
		h.invokeRead(1, FFinalRead, 0)
		h.done(1, OK, FFinalRead, seenKeys(2, 0))
		want(t, h.check(Options{}), KLost, 2)
	})
	t.Run("an indeterminate write is either complete or absent", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, Info, rowsAt(1, 0, 1)...)
		h.write(0, 2, Info, rowsAt(2, 0, 1)...)
		h.write(0, 3, Info, rowsAt(3, 0, 1)...)
		h.invokeRead(1, FFinalRead, 0)
		h.done(1, OK, FFinalRead, seenKeys(1, 0, 1), seenKeys(2, 1)) // 1 complete, 2 partial, 3 absent
		r := h.check(Options{})
		want(t, r, KPartialFinal, 1)
		want(t, r, KLost, 0)
	})
	t.Run("a delete that did not stay", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, OK, rowsAt(1, 0, 1)...)
		h.invoke(0, FRetire, 1, rowsAt(1, 0, 1)...)
		h.done(0, OK, FRetire)
		h.invokeRead(1, FFinalRead, 0)
		h.done(1, OK, FFinalRead, seenKeys(1, 1))
		want(t, h.check(Options{}), KLostDelete, 1)
	})
	t.Run("a rolled back write seen in the final state", func(t *testing.T) {
		h := newHist()
		h.write(0, 1, Fail, rowsAt(1, 0, 1)...)
		h.invokeRead(1, FFinalRead, 0)
		h.done(1, OK, FFinalRead, seenKeys(1, 0))
		want(t, h.check(Options{}), KAborted, 1)
	})
}

// Causal order is not promised: the checker reports it as information and the history stays valid.
func TestCausalInversionIsInformationOnly(t *testing.T) {
	h := newHist()
	h.invokeRead(9, FRead, 1) // the reader starts first
	h.invoke(0, FWrite, 1, rowsAt(1, 0, 1)...)
	h.done(0, OK, FWrite)                   // post A acknowledged
	h.write(1, 2, OK, rowsAt(2, 2, 3)...)   // the reply B begins after A was acknowledged
	h.done(9, OK, FRead, seenKeys(2, 2, 3)) // the reader sees B and not A
	r := h.check(Options{})
	want(t, r, KCausal, 1)
	if !r.Valid() {
		t.Errorf("causal order must not make the history invalid:\n%s", r)
	}
	if len(r.Violations) != 0 || len(r.Infos) != 1 || r.Infos[0].Violation {
		t.Errorf("violations %v infos %v", r.Violations, r.Infos)
	}
}

func TestStatementShapesCoverOnlyTheirTransactions(t *testing.T) {
	h := newHist()
	h.write(0, 1, OK, rowsAt(1, 0, 1)...)
	h.write(0, 2, OK, rowsAt(2, 0, 1)...)
	// a keys read of transaction 2 only: transaction 1 is not in scope, so it is not stale
	h.r.Add(Event{Process: 1, Type: Invoke, F: FRead, Txs: []int64{2}})
	h.r.Add(Event{Process: 1, Type: OK, F: FRead, Seen: []Seen{seenKeys(2, 0, 1)}})
	if r := h.check(Options{}); !r.Valid() || len(r.Counts) != 0 {
		t.Errorf("%s", r)
	}
	// ... and one that misses transaction 2 is stale
	h.r.Add(Event{Process: 1, Type: Invoke, F: FRead, Txs: []int64{2}})
	h.r.Add(Event{Process: 1, Type: OK, F: FRead})
	want(t, h.check(Options{}), KStale, 1)
}

func TestAReadThatNeverCompletedIsIgnored(t *testing.T) {
	h := newHist()
	h.write(0, 1, OK, rowsAt(1, 0, 1)...)
	h.invokeRead(1, FRead, 1)
	h.done(1, Info, FRead)
	h.invokeRead(1, FRead, 1) // never completed
	if r := h.check(Options{}); !r.Valid() || len(r.Counts) != 0 {
		t.Errorf("%s", r)
	}
}

func TestHistoryRoundTrip(t *testing.T) {
	h := newHist()
	h.write(0, 1, OK, rowsAt(1, 0, 1)...)
	h.invokeRead(1, FRead, 1)
	h.done(1, OK, FRead, seenKeys(1, 0))
	h.r.Add(Event{Process: -1, Type: NemesisEvent, F: "kill", Note: "start"})
	var buf bytes.Buffer
	if err := WriteHistory(&buf, h.r.Events()); err != nil {
		t.Fatal(err)
	}
	back, err := ReadHistory(&buf)
	if err != nil {
		t.Fatal(err)
	}
	a, b := Check(h.r.Events(), Options{}), Check(back, Options{})
	if a.String() != b.String() || b.Count(KFractured) != 1 || b.Stats.NemesisEvents != 1 {
		t.Errorf("the history changed in the round trip:\n%s\n%s", a, b)
	}
	if _, err := ReadHistory(strings.NewReader("{not json}\n")); err == nil {
		t.Error("a bad line was accepted")
	}
}

func TestExampleCapKeepsExactCounts(t *testing.T) {
	h := newHist()
	for i := int64(1); i <= 30; i++ {
		h.write(0, i, OK, rowsAt(i, 0, 1)...)
		h.invokeRead(1, FRead, i)
		h.done(1, OK, FRead, seenKeys(i, 0))
	}
	r := h.check(Options{MaxExamples: 5})
	want(t, r, KFractured, 30)
	n := 0
	for _, a := range r.Violations {
		if a.Kind == KFractured {
			n++
		}
	}
	if n != 5 {
		t.Errorf("%d examples kept, want 5", n)
	}
}
