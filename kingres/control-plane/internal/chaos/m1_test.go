// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import "testing"

func w(key string, inv, comp int64, t OpType) Record {
	return Record{Rec: RecOp, Op: "write", Key: key, InvokeNs: inv, CompleteNs: comp, Type: t}
}

const msn = int64(1_000_000)

// Two keys, one of which (b) is on the group that lost its primary: a is never affected. b has its last success at 10 s, a failed write at 11 s and the
// first success again at 41 s: M1 is 31 s from the last success to the first success after. The whole database never stopped (a went on), so the first
// figure is the one of the first key to fail.
func TestComputeM1TwoKeys(t *testing.T) {
	h := &History{Ops: []Record{
		w("a", 0, 5*msn, OK), w("a", 20_000*msn, 20_005*msn, OK), w("a", 40_000*msn, 40_005*msn, OK),
		w("b", 0, 5*msn, OK), w("b", 9_000*msn, 10_000*msn, OK), w("b", 11_000*msn, 11_500*msn, Info), w("b", 25_000*msn, 25_300*msn, Fail),
		w("b", 41_000*msn, 41_020*msn, OK), w("b", 42_000*msn, 42_010*msn, OK),
	}}
	r, err := ComputeM1(h, 10_500*msn)
	if err != nil {
		t.Fatal(err)
	}
	if r.Keys != 2 || r.Affected != 1 || r.Unrecovered != 0 {
		t.Fatalf("keys %d affected %d unrecovered %d", r.Keys, r.Affected, r.Unrecovered)
	}
	if r.M1MaxMs != 31020 { // 10000 -> 41020
		t.Fatalf("M1 max %v want 31020", r.M1MaxMs)
	}
	if r.FailedWrites != 1 || r.InfoWrites != 1 {
		t.Fatalf("failed %d info %d", r.FailedWrites, r.InfoWrites)
	}
	// a wrote successfully at 20 s and 40 s while b was down: the database as a whole recovered at 20.005 s, from the last success before 11 s
	if r.M1FirstMs <= 0 || r.M1FirstMs >= r.M1AllMs {
		t.Fatalf("first %v all %v", r.M1FirstMs, r.M1AllMs)
	}
}

// A fault that no client noticed gives Affected 0, and a key that never recovers is counted.
func TestComputeM1NoticedAndUnrecovered(t *testing.T) {
	h := &History{Ops: []Record{w("a", 0, 5*msn, OK), w("a", 20_000*msn, 20_005*msn, OK)}}
	r, err := ComputeM1(h, 10_000*msn)
	if err != nil || r.Affected != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	h = &History{Ops: []Record{w("a", 0, 5*msn, OK), w("a", 11_000*msn, 11_500*msn, Fail), w("a", 12_000*msn, 12_100*msn, Fail)}}
	r, err = ComputeM1(h, 10_000*msn)
	if err != nil || r.Affected != 1 || r.Unrecovered != 1 || r.FirstFailNs != 11_000*msn {
		t.Fatalf("%v %+v", err, r)
	}
	if _, err = ComputeM1(&History{}, 0); err == nil {
		t.Fatal("a history without writes must be refused")
	}
}
