// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package avworld

import (
	"sync"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Session is a node of the test cluster that signs in again when kingresd answers 401: a restart of kingresd (the nemesis
// N2, or a bounce of a dead instance) ends the session token the node holds, and every later read of the REST API would
// fail, so the cluster would never look stable again.
type Session struct {
	N        Node
	SetToken func(string) // makes the node send the new token
	mu       sync.Mutex
}

// Do is the node's Do; on 401 it makes one sign-in attempt (no retry loop: a node that is still starting answers 503 and the
// next poll tries again) and repeats the request once.
func (s *Session) Do(method, path string, body any, headers map[string]string) (int, map[string]any) {
	st, out := s.N.Do(method, path, body, headers)
	if st != 401 || path == "/auth/login" {
		return st, out
	}
	s.mu.Lock()
	lst, lb := s.N.Do("POST", "/auth/login", map[string]any{"username": clustertest.AdminUser, "password": clustertest.AdminPass, "issueToken": true}, map[string]string{"Authorization": ""})
	if tok, _ := lb["token"].(string); lst == 200 && tok != "" {
		s.SetToken(tok)
	}
	s.mu.Unlock()
	if lst != 200 {
		return st, out
	}
	return s.N.Do(method, path, body, headers)
}

// WaitTask is the node's WaitTask (its requests use the token that Do renews).
func (s *Session) WaitTask(id any, d time.Duration) map[string]any { return s.N.WaitTask(id, d) }

// Node is the part of a test node that a Session uses (clustertest.Node).
type Node interface {
	Do(method, path string, body any, headers map[string]string) (int, map[string]any)
	WaitTask(id any, d time.Duration) map[string]any
}
