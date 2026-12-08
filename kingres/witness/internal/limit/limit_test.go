// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package limit

import (
	"strconv"
	"testing"
	"time"
)

func TestBuckets(t *testing.T) {
	b := New(3, time.Minute)
	now := time.Unix(1000, 0)
	for i := 0; i < 3; i++ {
		if ok, _ := b.Allow("a", now); !ok {
			t.Fatal("burst")
		}
	}
	ok, wait := b.Allow("a", now)
	if ok || wait <= 0 || wait > time.Minute {
		t.Fatalf("%v %v", ok, wait)
	}
	if ok, _ := b.Allow("b", now); !ok {
		t.Fatal("keys are independent")
	}
	if ok, _ := b.Allow("a", now.Add(21*time.Second)); !ok {
		t.Fatal("one token refills in 20 s")
	}
	if ok, _ := b.Allow("a", now.Add(21*time.Second)); ok {
		t.Fatal("only one")
	}
}

func TestBucketTableIsBounded(t *testing.T) {
	b := New(1, time.Minute)
	now := time.Unix(1000, 0)
	maxKeys = 100
	defer func() { maxKeys = 10000 }()
	refused := 0
	for i := 0; i < maxKeys+50; i++ {
		if ok, _ := b.Allow(strconv.Itoa(i), now); !ok {
			refused++
		}
	}
	if refused != 0 || len(b.m) > maxKeys {
		t.Fatalf("%d refused, %d keys", refused, len(b.m))
	}
	if ok, _ := b.Allow("late", now.Add(2*time.Minute)); !ok {
		t.Fatal("idle keys are dropped")
	}
}

func TestDaily(t *testing.T) {
	d := NewDaily(2)
	now := time.Unix(1000, 0)
	if !d.Allow("k", now) || !d.Allow("k", now.Add(time.Hour)) || d.Allow("k", now.Add(2*time.Hour)) {
		t.Fatal("cap")
	}
	if !d.Allow("k", now.Add(25*time.Hour)) {
		t.Fatal("the first fell out of the window")
	}
	if !d.Allow("other", now) {
		t.Fatal("keys are independent")
	}
}
