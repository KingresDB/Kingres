// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgtest

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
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

// TestBindFailureInLogs: only a TCP bind failure with "Address already in use" is a clash; a Unix-socket failure
// and an unrelated failure are not.
func TestBindFailureInLogs(t *testing.T) {
	cases := map[string]struct {
		text string
		want bool
	}{
		"ipv4":   {"LOG:  could not bind IPv4 address \"127.0.0.1\": Address already in use\nFATAL:  could not create any TCP/IP sockets\n", true},
		"ipv6":   {"LOG:  could not bind IPv6 address \"::1\": Address already in use\n", true},
		"unix":   {"LOG:  could not bind Unix address \"/x/.s.PGSQL.5\": Address already in use\n", false},
		"other":  {"FATAL:  data directory has invalid permissions\n", false},
		"denied": {"LOG:  could not bind IPv4 address \"127.0.0.1\": Permission denied\n", false},
	}
	for name, c := range cases {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "log"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "log", "postgresql-Mon.log"), []byte(c.text), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := bindFailureInLogs(dir); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	if bindFailureInLogs(t.TempDir()) {
		t.Error("an empty data directory is no clash")
	}
}
