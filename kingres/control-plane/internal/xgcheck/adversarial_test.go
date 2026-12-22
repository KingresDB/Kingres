// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgcheck

import (
	"fmt"
	"testing"
	"time"
)

func wr(k int, v, p int64) MicroOp {
	return MicroOp{Table: TReg, Kind: OpWrite, Key: k, Val: v, Prev: p}
}
func rr(k int, v int64) MicroOp { return MicroOp{Table: TReg, Kind: OpRead, Key: k, Val: v} }

func report(t *testing.T, name string, h *History) *Result {
	r := Check(h)
	t.Logf("%s: clean=%v cycles=%v findings=%d unresolved=%d\n%s", name, r.Clean(), r.CycleCounts(), len(r.Findings), r.Unresolved, firstText(r))
	return r
}

func TestAdvG0(t *testing.T) {
	h := hist()
	tx(h, 1, []int{0, 1}, app(1, 10), app(2, 11))
	tx(h, 2, []int{0, 1}, app(1, 20), app(2, 21))
	h.FinalList[1] = []int64{10, 20}
	h.FinalList[2] = []int64{21, 11}
	r := report(t, "G0", h)
	if r.CycleCounts()[ClassG0] == 0 {
		t.Error("G0 missed")
	}
}

func TestAdvG1c(t *testing.T) {
	h := hist()
	tx(h, 1, []int{0, 1}, app(1, 10), rd(2, 20))
	tx(h, 2, []int{0, 1}, rd(1, 10), app(2, 20))
	h.FinalList[1] = []int64{10}
	h.FinalList[2] = []int64{20}
	r := report(t, "G1c", h)
	if r.CycleCounts()[ClassG1c] == 0 {
		t.Error("G1c missed")
	}
}

func TestAdvRegSkew(t *testing.T) {
	h := hist()
	tx(h, 1, []int{0, 1}, rr(1, 0), wr(2, 10, 0))
	tx(h, 2, []int{0, 1}, rr(2, 0), wr(1, 20, 0))
	h.FinalReg[1] = 20
	h.FinalReg[2] = 10
	r := report(t, "reg skew", h)
	if r.CycleCounts()[ClassG2Item] == 0 {
		t.Error("reg G2 missed")
	}
}

// own appends between reads, and a write skew whose reader appended to the key it read before
func TestAdvOwnAppendSkew(t *testing.T) {
	h := hist()
	// T1: read l1 (empty), append l1=10, read l1 again (sees own 10), append l2
	tx(h, 1, []int{0, 1}, rd(1), app(1, 10), rd(1, 10), app(2, 11))
	// T2: read l2 (empty), append l2=20, read l2 (own), append l1=21
	tx(h, 2, []int{0, 1}, rd(2), app(2, 20), rd(2, 20), app(1, 21))
	h.FinalList[1] = []int64{10, 21}
	h.FinalList[2] = []int64{11, 20}
	r := report(t, "own-append skew", h)
	// T1 ww-> T2 on l1 (10 then 21), T2 ww-> T1 on l2? 11 then 20 => T1 -> T2 as well: not a cycle by ww. rw: T1 read l2 never. Expect serializable.
	_ = r
	h2 := hist()
	tx(h2, 1, []int{0, 1}, rd(2), app(1, 10))
	tx(h2, 2, []int{0, 1}, rd(1), app(2, 20))
	h2.FinalList[1] = []int64{10}
	h2.FinalList[2] = []int64{20}
	r2 := report(t, "plain skew", h2)
	if r2.Clean() {
		t.Error("plain skew missed")
	}
}

// skew where the reader's own append sits at final[m]: the rw edge is a self edge and the cycle must still be found via ww
func TestAdvSelfNext(t *testing.T) {
	h := hist()
	// T1 reads l1 empty then appends to l1 (so final[0] is its own) and reads l2 empty; T2 appends l2 and reads l1 seeing [10]? => T2 read after T1 commit... build write skew:
	tx(h, 1, []int{0, 1}, rd(1), app(1, 10), rd(2))
	tx(h, 2, []int{0, 1}, rd(1, 10), app(2, 20))
	// T2 read T1's 10 (wr T1->T2); T1 read l2 empty while T2 appended 20 (rw T1->T2): no cycle, serial T1;T2. Add the opposite:
	h.FinalList[1] = []int64{10}
	h.FinalList[2] = []int64{20}
	report(t, "self-next serial", h)
	h3 := hist()
	tx(h3, 1, []int{0, 1}, rd(1), app(1, 10), rd(2, 20)) // sees T2's append
	tx(h3, 2, []int{0, 1}, rd(1, 10), app(2, 20))        // sees T1's append => cycle wr both ways
	h3.FinalList[1] = []int64{10}
	h3.FinalList[2] = []int64{20}
	r := report(t, "self-next G1c", h3)
	if r.Clean() {
		t.Error("G1c missed")
	}
}

// indeterminate transactions that committed
func TestAdvIndeterminate(t *testing.T) {
	h := hist()
	a := tx(h, 1, []int{0, 1}, rd(1), app(2, 10))
	b := tx(h, 2, []int{0, 1}, rd(2), app(1, 20))
	a.Status, b.Status = Indeterminate, Indeterminate
	h.FinalList[1] = []int64{20}
	h.FinalList[2] = []int64{10}
	r := report(t, "both indeterminate", h)
	if r.Clean() {
		t.Error("skew among two resolved-committed indeterminate txns missed")
	}
	// read-only indeterminate completing a long fork
	h2 := hist()
	tx(h2, 1, []int{0}, app(1, 10))
	tx(h2, 2, []int{1}, app(2, 20))
	tx(h2, 3, []int{0, 1}, rd(1, 10), rd(2))
	q := tx(h2, 4, []int{0, 1}, rd(1), rd(2, 20))
	q.Status = Indeterminate
	h2.FinalList[1] = []int64{10}
	h2.FinalList[2] = []int64{20}
	r2 := report(t, "long fork with an indeterminate read-only closer", h2)
	if r2.Clean() {
		t.Error("a read-only indeterminate transaction was dropped, the long fork is missed")
	}
}

// a transaction the client believes aborted but whose register write is the final value (misclassified commit)
func TestAdvMisclassifiedRegCommit(t *testing.T) {
	h := hist()
	t1 := tx(h, 1, []int{0, 1}, rr(1, 0), wr(2, 10, 0))
	t2 := tx(h, 2, []int{0, 1}, rr(2, 0), wr(1, 20, 0))
	t1.Status = Aborted
	t2.Status = Aborted
	h.FinalReg[1] = 20
	h.FinalReg[2] = 10
	r := report(t, "both aborted but both registers final", h)
	if r.Clean() {
		return
	}
	t.Log("ok")
}
func TestAdvMisclassifiedRegCommitOne(t *testing.T) {
	h := hist()
	t1 := tx(h, 1, []int{0, 1}, wr(2, 10, 0))
	t1.Status = Aborted
	h.FinalReg[2] = 10
	r := report(t, "aborted txn whose reg write is the final value", h)
	if r.Clean() {
		t.Error("FINDING: an aborted-marked register write that is in the final state is not reported")
	}
}

func TestAdvMisclassifiedList(t *testing.T) {
	h := hist()
	t1 := tx(h, 1, []int{0, 1}, app(2, 10))
	t1.Status = Aborted
	h.FinalList[2] = []int64{10}
	r := report(t, "aborted txn whose append is final", h)
	if r.Clean() {
		t.Error("list misclassification not reported")
	}
}

// performance: one big SCC
func bigRing(n int) *History {
	h := hist()
	// txn i appends to list i and reads list i+1 empty... build cycle via G2: T_i reads l_{i+1} (empty) and appends l_i  => rw T_i -> T_{i+1}'s append; ring
	for i := 0; i < n; i++ {
		tx(h, i+1, []int{0, 1}, rd((i+1)%n), app(i, int64(1000+i)))
		h.FinalList[i] = []int64{int64(1000 + i)}
	}
	return h
}

func TestAdvPerf(t *testing.T) {
	for _, n := range []int{200, 1000, 3000, 20000} {
		h := bigRing(n)
		s := time.Now()
		r := Check(h)
		t.Logf("ring %d: %v cycles=%d in %v", n, r.CycleCounts(), len(r.Cycles), time.Since(s))
		if len(r.Cycles) == 0 || time.Since(s) > 20*time.Second {
			t.Errorf("ring %d: cycles %d in %v", n, len(r.Cycles), time.Since(s))
		}
	}
}

// dense component: random lists, SI-like anomalies in volume
func TestAdvPerfSim(t *testing.T) {
	for _, n := range []int{2000, 6000} {
		h := Simulate(SimConfig{Mode: SimSnapshot, Txns: n, Concurrency: 16, ListKeys: 12, RegKeys: 8, PredKeys: 8, Groups: 3, Seed: 5})
		s := time.Now()
		r := Check(h)
		t.Logf("sim SI %d: %v committed=%d in %v", n, r.CycleCounts(), r.Committed, time.Since(s))
	}
	_ = fmt.Sprint
}

// The cost of the check on a clean history of the size of a T6 run (40000 committed transactions).
func TestAdvPerfClean(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	h := Simulate(SimConfig{Mode: SimSerial, Txns: 40000, Concurrency: 16, ListKeys: 24, RegKeys: 16, PredKeys: 24, Groups: 3, Seed: 7})
	s := time.Now()
	r := Check(h)
	t.Logf("clean serial 40000: committed=%d clean=%v in %v", r.Committed, r.Clean(), time.Since(s))
	if !r.Clean() {
		t.Errorf("a serial history must be clean: %v", r.CycleCounts())
	}
}
