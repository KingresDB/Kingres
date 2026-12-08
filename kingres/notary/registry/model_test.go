// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package registry

import (
	"fmt"
	"math/rand"
	"testing"
)

// TestModelRandomInterleavings runs random interleavings of honest and malicious submissions against a small model of what the registry
// must do: an honest extension of the registered head is accepted, anything else is refused and changes nothing, two signed checkpoints of
// one size freeze a log once reported, and the registered head of a log is always a checkpoint of its honest history.
func TestModelRandomInterleavings(t *testing.T) {
	for seed := int64(1); seed <= 40; seed++ {
		runModel(t, seed, 300)
	}
}

func runModel(t *testing.T, seed int64, steps int) {
	rng := rand.New(rand.NewSource(seed))
	const nlogs = 3
	var logs []*tlog
	var forks []*tlog // forks[i] shares the key and a prefix of logs[i] and then differs
	var cfgs []LogConfig
	for i := 0; i < nlogs; i++ {
		l := newLog(t, fmt.Sprintf("kingres.test/m%d", i), "h")
		l.grow(160)
		logs = append(logs, l)
		cfgs = append(cfgs, l.config())
	}
	r := mustNew(t, Genesis{Logs: cfgs})
	head := make([]int, nlogs)
	frozen := make([]bool, nlogs)
	var txs [][]byte
	var results []Result
	var heights []int64

	do := func(tx []byte, h int64) Result {
		t.Helper()
		before := r.StateHash()
		c := r.Check(tx)
		res := r.Apply(h, tx)
		if c != res {
			t.Fatalf("seed %d: Check %+v differs from Apply %+v", seed, c, res)
		}
		if !res.OK() && r.StateHash() != before {
			t.Fatalf("seed %d: a refused transaction changed the state: %+v", seed, res)
		}
		txs = append(txs, tx)
		heights = append(heights, h)
		results = append(results, res)
		return res
	}

	for step := 1; step <= steps; step++ {
		i := rng.Intn(nlogs)
		l := logs[i]
		h := int64(step)
		switch a := rng.Intn(10); a {
		case 0, 1, 2, 3: // honest extension
			size := head[i] + 1 + rng.Intn(6)
			if size > 150 {
				continue
			}
			res := do(l.submit(t, head[i], size), h)
			if frozen[i] {
				if res.Code != CodeFrozen {
					t.Fatalf("seed %d: a frozen log took a submission: %+v", seed, res)
				}
				continue
			}
			if !res.OK() {
				t.Fatalf("seed %d step %d: an honest extension %d->%d was refused: %+v", seed, step, head[i], size, res)
			}
			head[i] = size
		case 4: // repeat of the head
			if head[i] == 0 {
				continue
			}
			res := do(l.submit(t, head[i], head[i]), h)
			if frozen[i] {
				if res.Code != CodeFrozen {
					t.Fatalf("seed %d: frozen: %+v", seed, res)
				}
			} else if !res.OK() || res.Kind != "noop" {
				t.Fatalf("seed %d: repeat of the head: %+v", seed, res)
			}
		case 5: // stale or rolled back
			if head[i] < 2 {
				continue
			}
			old := rng.Intn(head[i])
			res := do(l.submit(t, old, head[i]+1), h)
			if res.OK() {
				t.Fatalf("seed %d: a stale old size was accepted: %+v", seed, res)
			}
			res = do(l.submit(t, head[i], rng.Intn(head[i])), h)
			if res.OK() {
				t.Fatalf("seed %d: a rollback was accepted: %+v", seed, res)
			}
		case 6: // a fork that shares a prefix shorter than the head
			if head[i] < 2 {
				continue
			}
			f := l.fork(rng.Intn(head[i]-1)+1, fmt.Sprintf("f%d", step))
			f.grow(170 - len(f.leaves))
			forks = append(forks[:0], f)
			size := head[i] + rng.Intn(4)
			res := do(f.submit(t, head[i], size), h)
			if res.OK() {
				t.Fatalf("seed %d: a fork was accepted: %+v", seed, res)
			}
			if size == head[i] && !frozen[i] {
				// the evidence: the second history at the registered size
				rep := do(f.report(f.note(size)), h)
				if !rep.OK() {
					t.Fatalf("seed %d: the equivocation was not recorded: %+v", seed, rep)
				}
				frozen[i] = true
			}
		case 7: // a stranger's key
			s := newLog(t, l.origin, "s")
			s.priv = logs[(i+1)%nlogs].priv
			s.grow(170)
			if res := do(s.submit(t, head[i], head[i]+1), h); res.OK() {
				t.Fatalf("seed %d: a note of another key was accepted", seed)
			}
		case 8: // garbage evidence
			if res := do(l.report(l.note(5), l.note(5)), h); res.OK() {
				t.Fatalf("seed %d: evidence without a conflict was accepted", seed)
			}
			if res := do([]byte(fmt.Sprintf(`{"v":1,"kind":"report","report":{"type":"refusal","note":"%d"}}`, step)), h); res.OK() {
				t.Fatalf("seed %d: garbage evidence", seed)
			}
		case 9: // a bad proof for an honest note
			res := do(l.badProofSubmit(head[i], head[i]+3), h)
			if res.OK() {
				t.Fatalf("seed %d: a bad proof was accepted", seed)
			}
		}
		// invariant: the registered head is a checkpoint of the honest history
		for j := 0; j < nlogs; j++ {
			e, _ := r.Lookup(logs[j].origin)
			if int(e.State.Size) != head[j] {
				t.Fatalf("seed %d step %d: log %d registered size %d, model %d", seed, step, j, e.State.Size, head[j])
			}
			if head[j] > 0 {
				want := Root(logs[j].leaves[:head[j]])
				if e.State.Root != b64Root(want) {
					t.Fatalf("seed %d: log %d registered a root that is not its honest history's", seed, j)
				}
			}
			if (e.Equivocation != nil) != frozen[j] {
				t.Fatalf("seed %d: log %d frozen %v but equivocation %v", seed, j, frozen[j], e.Equivocation != nil)
			}
		}
	}
	_ = forks

	// replay: the same transactions at the same heights on a fresh registry give the same results and the same hash
	r2 := mustNew(t, Genesis{Logs: cfgs})
	for k, tx := range txs {
		if res := r2.Apply(heights[k], tx); res != results[k] {
			t.Fatalf("seed %d: replay of transaction %d: %+v, first run %+v", seed, k, res, results[k])
		}
	}
	if r2.StateHash() != r.StateHash() {
		t.Fatalf("seed %d: replay gave another hash", seed)
	}
	u, err := Unmarshal(r.Marshal())
	if err != nil || u.StateHash() != r.StateHash() {
		t.Fatalf("seed %d: round trip: %v", seed, err)
	}
}

// TestReplayIsDeterministic applies one recorded sequence five times, with the snapshot of a fresh process in between, and requires equal hashes
// at every height.
func TestReplayIsDeterministic(t *testing.T) {
	var logs []*tlog
	var cfgs []LogConfig
	for i := 0; i < 5; i++ {
		l := newLog(t, fmt.Sprintf("kingres.test/d%d", i), "d")
		l.grow(80)
		logs = append(logs, l)
		cfgs = append(cfgs, l.config())
	}
	rng := rand.New(rand.NewSource(7))
	type step struct {
		h  int64
		tx []byte
	}
	var seq []step
	head := make([]int, len(logs))
	for h := int64(1); h <= 120; h++ {
		i := rng.Intn(len(logs))
		size := head[i] + 1 + rng.Intn(3)
		if size > 79 {
			continue
		}
		seq = append(seq, step{h, logs[i].submit(t, head[i], size)})
		if rng.Intn(5) == 0 {
			seq = append(seq, step{h, logs[i].badProofSubmit(head[i], size+1)})
		}
		head[i] = size
	}
	var ref []Hash
	for run := 0; run < 5; run++ {
		r := mustNew(t, Genesis{Logs: cfgs})
		var hs []Hash
		for k, s := range seq {
			r.Apply(s.h, s.tx)
			hs = append(hs, r.StateHash())
			if run%2 == 1 && k%17 == 0 { // restart from a snapshot
				var err error
				if r, err = Unmarshal(r.Marshal()); err != nil {
					t.Fatal(err)
				}
				if r.StateHash() != hs[len(hs)-1] {
					t.Fatal("hash changed through a snapshot")
				}
			}
		}
		if ref == nil {
			ref = hs
			continue
		}
		for k := range hs {
			if hs[k] != ref[k] {
				t.Fatalf("run %d differs at step %d", run, k)
			}
		}
	}
}

func FuzzDecideTx(f *testing.F) {
	l := newLog(f, "kingres.test/fz", "z")
	l.grow(20)
	cfg := l.config()
	cfg.Epochs = true
	cfg.Successors = []string{"kingres.test/fz.2"}
	fork := l.fork(2, "k")
	fork.grow(20)
	for _, tx := range [][]byte{
		l.submit(f, 0, 5), l.submit(f, 5, 9), l.badProofSubmit(0, 4), l.report(l.note(5), fork.note(5)), l.refusalReport(0, 3),
		l.closing(5, 2, "kingres.test/fz.2", l.priv), []byte(`{"v":1,"kind":"register_log"}`), []byte("{}"), nil,
	} {
		f.Add(tx)
	}
	f.Fuzz(func(t *testing.T, tx []byte) {
		r := mustNew(t, Genesis{Logs: []LogConfig{cfg}})
		r.Apply(1, l.submit(t, 0, 5))
		before := r.StateHash()
		c := r.Check(tx)
		a := r.Apply(2, tx)
		if c != a {
			t.Fatalf("check %+v apply %+v", c, a)
		}
		if !a.OK() && r.StateHash() != before {
			t.Fatal("a refused transaction changed the state")
		}
		if a.OK() {
			// an accepted transaction leaves a state that round-trips
			u, err := Unmarshal(r.Marshal())
			if err != nil || u.StateHash() != r.StateHash() {
				t.Fatalf("round trip: %v", err)
			}
		}
	})
}

func FuzzDecodeTx(f *testing.F) {
	f.Add([]byte(`{"v":1,"kind":"submit","old":3,"proof":["AAAA"],"note":"x"}`))
	f.Add([]byte(`{"v":1,"kind":"report","report":{"type":"equivocation","notes":["a","b"]}}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		tx, err := DecodeTx(b)
		if err == nil && tx.V != Version {
			t.Fatal("version")
		}
	})
}
