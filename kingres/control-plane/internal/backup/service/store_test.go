// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
)

// A follower that has just restarted may not take the key for a few seconds: the push is tried again before the repository that is being made is dropped.
func TestAKeyPushIsTriedAgainWhileServersDoNotTakeIt(t *testing.T) {
	calls := 0
	err := retryServers(context.Background(), 4, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return &credsvc.ServersError{Op: "stage", Servers: []string{"127.0.0.3"}}
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("calls %d, error %v: want 3 calls and success", calls, err)
	}
}

func TestAKeyPushGivesUpAfterTheAttemptsAndOnOtherErrors(t *testing.T) {
	calls := 0
	err := retryServers(context.Background(), 3, time.Millisecond, func() error {
		calls++
		return &credsvc.ServersError{Op: "stage", Servers: []string{"127.0.0.3"}}
	})
	var se *credsvc.ServersError
	if !errors.As(err, &se) || calls != 3 {
		t.Fatalf("calls %d, error %v: want 3 calls and the servers error", calls, err)
	}
	calls = 0
	other := errors.New("no store")
	if err := retryServers(context.Background(), 3, time.Millisecond, func() error { calls++; return other }); !errors.Is(err, other) || calls != 1 {
		t.Fatalf("an error that is not about servers must not be repeated: calls %d, error %v", calls, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls = 0
	if err := retryServers(ctx, 3, time.Hour, func() error { calls++; return &credsvc.ServersError{Op: "stage"} }); err == nil || calls != 1 {
		t.Fatalf("a cancelled call must stop at once: calls %d, error %v", calls, err)
	}
}

// The answer names what each server said, so that a repository that is refused says why (unreachable, or the code of the refusal).
func TestTheRefusalOfAKeyNamesWhatEachServerAnswered(t *testing.T) {
	err := storeProblem(&credsvc.ServersError{Op: "stage", Servers: []string{"127.0.0.3", "127.0.0.4"},
		Why: map[string]string{"127.0.0.3": "unreachable", "127.0.0.4": "refused: no_record"}})
	if !errors.Is(err, ErrUnreachable) {
		t.Fatalf("want ErrUnreachable, got %v", err)
	}
	for _, w := range []string{"127.0.0.3 unreachable", "127.0.0.4 refused: no_record"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%q is not in %q", w, err.Error())
		}
	}
}
