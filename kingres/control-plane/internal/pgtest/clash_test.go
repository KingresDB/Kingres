// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgtest

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
)

// TestRetryOnClashRetriesOnlyAClash: a clash is tried again with the next attempt, any other failure ends at once,
// and a clash that does not go away stops after the limit.
func TestRetryOnClashRetriesOnlyAClash(t *testing.T) {
	clash, other := error(portClash{errors.New("clash")}), errors.New("other")

	calls := 0
	if err := retryOnClash(5, func(i int) error {
		calls++
		if i < 2 {
			return clash
		}
		return nil
	}); err != nil || calls != 3 {
		t.Fatalf("two clashes then success: err %v after %d calls, want nil after 3", err, calls)
	}

	calls = 0
	if err := retryOnClash(5, func(int) error { calls++; return other }); !errors.Is(err, other) || calls != 1 {
		t.Fatalf("another failure: err %v after %d calls, want it returned after 1", err, calls)
	}

	calls = 0
	if err := retryOnClash(5, func(int) error { calls++; return clash }); !isPortClash(err) || calls != 5 {
		t.Fatalf("a clash every time: err %v after %d calls, want the clash after 5", err, calls)
	}
}

// TestStartSurvivesAPortTakenAfterTheCheck provokes the race: the port FreePort handed out is taken by another
// program after the check and before the postmaster binds it. Start must retry with another port and succeed.
func TestStartSurvivesAPortTakenAfterTheCheck(t *testing.T) {
	if !Available() {
		t.Skip("KINGRES_PG_BIN is not set")
	}
	var held net.Listener
	var first int
	afterPortChosen = func(port int) {
		if held != nil {
			return // only the first attempt is disturbed
		}
		l, err := net.Listen("tcp", ":"+strconv.Itoa(port))
		if err != nil {
			t.Errorf("holding port %d: %v", port, err)
			return
		}
		held, first = l, port
	}
	t.Cleanup(func() {
		afterPortChosen = nil
		if held != nil {
			_ = held.Close()
		}
	})
	in := Start(t, nil)
	if held == nil {
		t.Fatal("the hook did not run")
	}
	if in.Port == first {
		t.Fatalf("the instance claims the held port %d", first)
	}
	c := in.Connect(t, "postgres")
	var one int
	if err := c.QueryRow(context.Background(), "SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("the instance on port %d does not answer: %v", in.Port, err)
	}
}
