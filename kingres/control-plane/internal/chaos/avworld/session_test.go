// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"testing"
	"time"
)

type fakeNode struct {
	token, want string
	calls       []string
	loginStatus int
}

func (f *fakeNode) Do(method, path string, _ any, _ map[string]string) (int, map[string]any) {
	f.calls = append(f.calls, method+" "+path)
	if path == "/auth/login" {
		return f.loginStatus, map[string]any{"token": "fresh"}
	}
	if f.token != f.want {
		return 401, nil
	}
	return 200, map[string]any{"ok": true}
}
func (f *fakeNode) WaitTask(any, time.Duration) map[string]any { return nil }

// a node whose kingresd restarted answers 401 to the old token: the session signs in once and repeats the request
func TestSessionSignsInAgain(t *testing.T) {
	f := &fakeNode{token: "old", want: "fresh", loginStatus: 200}
	s := &Session{N: f, SetToken: func(tok string) { f.token = tok }}
	if st, b := s.Do("GET", "/replication/topology", nil, nil); st != 200 || b["ok"] != true {
		t.Fatalf("%d %v %v", st, b, f.calls)
	}
	if len(f.calls) != 3 {
		t.Fatalf("request, sign-in, request: %v", f.calls)
	}
	if st, _ := s.Do("GET", "/cluster", nil, nil); st != 200 || len(f.calls) != 4 {
		t.Fatalf("the new token is kept: %d %v", st, f.calls)
	}
}

// a node that cannot sign in yet (503) keeps its 401 answer and is tried again by the next poll
func TestSessionWhenSignInFails(t *testing.T) {
	f := &fakeNode{token: "old", want: "fresh", loginStatus: 503}
	s := &Session{N: f, SetToken: func(tok string) { f.token = tok }}
	if st, _ := s.Do("GET", "/cluster", nil, nil); st != 401 || len(f.calls) != 2 {
		t.Fatalf("%d %v", st, f.calls)
	}
}
