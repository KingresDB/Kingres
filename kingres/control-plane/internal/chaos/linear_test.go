// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package chaos

import (
	"reflect"
	"testing"
)

func linHist(f func(b *hb)) *History {
	b := &hb{}
	f(b)
	return &b.h
}

func linKinds(t *testing.T, h *History, budget int) []string {
	t.Helper()
	r, err := Check(h, Config{Linearizable: true, LinearizeBudget: budget})
	if err != nil {
		t.Fatal(err)
	}
	return r.Kinds()
}

func TestLinearizablePositiveControls(t *testing.T) {
	cases := map[string]func(b *hb){
		"sequential": func(b *hb) {
			b.op(WMono, "read", "k", 0, 0, 1*ms, OK, "a", 0) // the unwritten register is 0
			b.op(WMono, "write", "k", 1, 10*ms, 20*ms, OK, "a", 0)
			b.op(WMono, "read", "k", 1, 30*ms, 40*ms, OK, "a", 0)
			b.op(WMono, "write", "k", 2, 50*ms, 60*ms, OK, "a", 0)
			b.op(WMono, "read", "k", 2, 70*ms, 80*ms, OK, "a", 0)
		},
		"a read that overlaps a write may return either value": func(b *hb) {
			b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "write", "k", 2, 20*ms, 60*ms, OK, "a", 0)
			b.op(WMono, "read", "k", 1, 30*ms, 40*ms, OK, "b", 0)
			b.op(WMono, "read", "k", 2, 35*ms, 45*ms, OK, "c", 0)
		},
		"an indeterminate write may be seen": func(b *hb) {
			b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "write", "k", 5, 20*ms, 30*ms, Info, "a", 0)
			b.op(WMono, "read", "k", 5, 100*ms, 110*ms, OK, "a", 0)
		},
		"an indeterminate write may be absent": func(b *hb) {
			b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "write", "k", 5, 20*ms, 30*ms, Info, "a", 0)
			b.op(WMono, "read", "k", 1, 100*ms, 110*ms, OK, "a", 0)
		},
		"keys are independent": func(b *hb) {
			b.op(WMono, "write", "x", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "write", "y", 9, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "read", "x", 1, 20*ms, 30*ms, OK, "a", 0)
			b.op(WMono, "read", "y", 9, 20*ms, 30*ms, OK, "a", 0)
		},
	}
	for name, f := range cases {
		if got := linKinds(t, linHist(f), 0); len(got) != 0 {
			t.Errorf("%s: flagged %v", name, got)
		}
	}
}

// The stale-read check of H-mono cannot see these: each needs the order of
// the whole history, not a pair of operations.
func TestLinearizableNegativeControls(t *testing.T) {
	cases := []struct {
		name string
		f    func(b *hb)
	}{
		{"reads go backwards while the write is still running", func(b *hb) {
			b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "write", "k", 2, 5*ms, 50*ms, OK, "a", 0)
			b.op(WMono, "read", "k", 2, 20*ms, 25*ms, OK, "b", 0)
			b.op(WMono, "read", "k", 1, 30*ms, 35*ms, OK, "c", 0)
		}},
		{"a value nobody wrote", func(b *hb) {
			b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "read", "k", 7, 20*ms, 30*ms, OK, "b", 0)
		}},
		{"a read of a write that failed", func(b *hb) {
			b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "write", "k", 3, 20*ms, 30*ms, Fail, "a", 0)
			b.op(WMono, "read", "k", 3, 40*ms, 50*ms, OK, "b", 0)
		}},
		{"an indeterminate write seen and then unseen", func(b *hb) {
			b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
			b.op(WMono, "write", "k", 5, 20*ms, 30*ms, Info, "a", 0)
			b.op(WMono, "read", "k", 5, 40*ms, 50*ms, OK, "b", 0)
			b.op(WMono, "read", "k", 1, 60*ms, 70*ms, OK, "b", 0)
		}},
	}
	for _, c := range cases {
		got := linKinds(t, linHist(c.f), 0)
		if !reflect.DeepEqual(got, []string{"HL/not_linearizable"}) {
			t.Errorf("%s: flagged %v, want exactly [HL/not_linearizable]", c.name, got)
		}
	}
}

func TestLinearizableIsOffUnlessAsked(t *testing.T) {
	h := linHist(func(b *hb) {
		b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
		b.op(WMono, "write", "k", 2, 5*ms, 50*ms, OK, "a", 0)
		b.op(WMono, "read", "k", 2, 20*ms, 25*ms, OK, "b", 0)
		b.op(WMono, "read", "k", 1, 30*ms, 35*ms, OK, "c", 0)
	})
	r, err := Check(h, Config{})
	if err != nil || len(r.Violations) != 0 {
		t.Fatalf("without the option the history passes the pair check: %v %v", err, r)
	}
}

func TestLinearizableUndecidedIsNeverAPass(t *testing.T) {
	h := linHist(func(b *hb) {
		for i := int64(1); i <= 12; i++ { // twelve concurrent writes, then an impossible read
			b.op(WMono, "write", "k", i, 0, 100*ms, OK, "a", 0)
		}
		b.op(WMono, "read", "k", 99, 200*ms, 210*ms, OK, "b", 0)
	})
	if got := linKinds(t, h, 50); !reflect.DeepEqual(got, []string{"HL/linearizability_undecided"}) {
		t.Fatalf("flagged %v", got)
	}
	if got := linKinds(t, h, 0); !reflect.DeepEqual(got, []string{"HL/not_linearizable"}) {
		t.Fatalf("with the default budget: %v", got)
	}
}

func TestLinearizableLongHistoryIsPractical(t *testing.T) {
	h := linHist(func(b *hb) {
		for k := 0; k < 20; k++ {
			key := string(rune('a' + k))
			for i := int64(1); i <= 1500; i++ {
				b.op(WMono, "write", key, i, i*10*ms, i*10*ms+3*ms, OK, "a", 0)
				b.op(WMono, "read", key, i, i*10*ms+5*ms, i*10*ms+6*ms, OK, "b", 0)
			}
		}
	})
	if got := linKinds(t, h, 0); len(got) != 0 {
		t.Fatalf("flagged %v", got)
	}
}

// A stale read is found by both checks, each under its own name.
func TestLinearizableAlsoSeesAStaleRead(t *testing.T) {
	h := linHist(func(b *hb) {
		b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
		b.op(WMono, "read", "k", 0, 20*ms, 30*ms, OK, "b", 0)
	})
	if got := linKinds(t, h, 0); !reflect.DeepEqual(got, []string{"HL/not_linearizable", "HM/stale_read"}) {
		t.Fatalf("flagged %v", got)
	}
}

// an indeterminate write that no read returned does not take part in the search: many of them do not make a key undecided
func TestLinearizableUnobservedInfoWritesAreFree(t *testing.T) {
	h := linHist(func(b *hb) {
		b.op(WMono, "write", "k", 1, 0, 10*ms, OK, "a", 0)
		for i := int64(100); i < 160; i++ { // sixty writes whose outcome is unknown, all concurrent
			b.op(WMono, "write", "k", i, 20*ms, 0, Info, "a", 0)
		}
		b.op(WMono, "read", "k", 1, 2000*ms, 2010*ms, OK, "b", 0)
	})
	if got := linKinds(t, h, 1000); len(got) != 0 {
		t.Fatalf("flagged %v", got)
	}
}
