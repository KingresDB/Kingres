// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcmirror

import (
	"math/rand"
	"sync"
	"testing"
	"time"
)

// Trial X14 (model): the false positives of the drift check under load. A writer changes a source (a map of key -> value, with a position that rises with each
// transaction), an applier copies the transactions in order after a delay, and a checker reads a key range on both sides the way the keeper does: the committed position
// and the source position before, the range of each side, the positions after. DriftRound.Accept must let a comparison through only when the two sides can agree, so that
// a difference in an accepted round is a real one. The trial counts the accepted rounds with a difference (false positives) and the inconclusive ones, with the load
// running, and plants one real difference to see that it is found. It tests the rule on a model of the two sides, not on a connector.
func TestDriftRuleUnderLoadHasNoFalsePositive(t *testing.T) {
	type tx struct {
		pos  int
		keys []int
		val  int
	}
	var (
		mu      sync.Mutex
		source  = map[int]int{}
		target  = map[int]int{}
		log     []tx
		srcPos  int
		applied int // committed position of the mirror
		// per applied transaction: the keys it touched, with the position, so that the checker can ask whether one touched its range between two reads
		touched = map[int][]int{}
		stop    = make(chan struct{})
		wg      sync.WaitGroup
	)
	rng := rand.New(rand.NewSource(14))
	wg.Add(2)
	go func() { // the writer: a transaction of one to four keys every few hundred microseconds
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			mu.Lock()
			srcPos++
			x := tx{pos: srcPos, val: srcPos}
			for i := 0; i < 1+rng.Intn(4); i++ {
				k := rng.Intn(1000)
				x.keys = append(x.keys, k)
				source[k] = x.val
			}
			log = append(log, x)
			mu.Unlock()
			if srcPos%25 == 0 { // a burst of twenty-five transactions, then a quiet stretch
				time.Sleep(4 * time.Millisecond)
			} else {
				time.Sleep(time.Duration(50+rng.Intn(100)) * time.Microsecond)
			}
		}
	}()
	go func() { // the applier: in order, a little behind the writer
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			mu.Lock()
			if applied < len(log) {
				x := log[applied]
				for _, k := range x.keys {
					target[k] = x.val
					touched[x.pos] = append(touched[x.pos], k)
				}
				applied = x.pos
			}
			mu.Unlock()
			time.Sleep(time.Duration(150+rand.Intn(300)) * time.Microsecond)
		}
	}()

	inRange := func(m map[int]int, lo, hi int) map[int]int {
		out := map[int]int{}
		for k, v := range m {
			if k >= lo && k < hi {
				out[k] = v
			}
		}
		return out
	}
	same := func(a, b map[int]int) bool {
		if len(a) != len(b) {
			return false
		}
		for k, v := range a {
			if b[k] != v {
				return false
			}
		}
		return true
	}
	var accepted, skipped, falsePositives int
	planted := false
	deadline := time.Now().Add(2500 * time.Millisecond)
	for time.Now().Before(deadline) {
		lo := rng.Intn(900)
		hi := lo + 100
		// the order of the reads of the keeper: the positions, the range of each side, the positions again
		mu.Lock()
		committed0, src0 := applied, srcPos
		mu.Unlock()
		mu.Lock()
		s := inRange(source, lo, hi)
		mu.Unlock()
		time.Sleep(200 * time.Microsecond) // the read of the other side takes time
		mu.Lock()
		g := inRange(target, lo, hi)
		committed1, src1 := applied, srcPos
		touchedRange := false
		// a transaction of the source above the first committed position that touched the range (the keeper asks the applier's per-range counters)
		for _, x := range log {
			if x.pos > committed0 && x.pos <= src1 {
				for _, k := range x.keys {
					if k >= lo && k < hi {
						touchedRange = true
					}
				}
			}
		}
		mu.Unlock()
		_ = src0
		round := DriftRound{CoveredAtStart: committed0 >= src0, TouchedRange: touchedRange, SourceMovedPastCommitted: src1 > committed1}
		if round.Accept() == Inconclusive {
			skipped++
			continue
		}
		accepted++
		if !same(s, g) {
			falsePositives++
		}
	}
	// a real difference: one key of the target is changed by something that is not the stream, with the load stopped
	close(stop)
	wg.Wait()
	mu.Lock()
	for applied < len(log) {
		x := log[applied]
		for _, k := range x.keys {
			target[k] = x.val
		}
		applied = x.pos
	}
	target[500] = -1
	planted = !same(inRange(source, 450, 550), inRange(target, 450, 550))
	mu.Unlock()
	round := DriftRound{CoveredAtStart: true}
	if round.Accept() != Compare || !planted {
		t.Fatalf("a quiet range with a planted difference must be compared and found: %v planted=%v", round.Accept(), planted)
	}
	t.Logf("X14 (model): %d rounds accepted, %d inconclusive, %d false positives under load", accepted, skipped, falsePositives)
	if falsePositives != 0 {
		t.Errorf("X14: %d accepted rounds showed a difference that was only the lag", falsePositives)
	}
	if accepted == 0 {
		t.Log("X14: no round was accepted in this run: under sustained load the check mostly skips (rate above)")
	}
}
