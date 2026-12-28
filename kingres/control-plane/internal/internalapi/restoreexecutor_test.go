// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
)

// While a cluster restore has the system database stopped no server can read the catalog or knows the leader. The calls of the restore are accepted from the server that the
// journal of the restore names as its executor (the executor that was started again goes on from its journal), and from nobody else.
func TestTheCallsOfARestoreAreAcceptedFromTheExecutorOfTheJournalWhenNoLeaderIsKnown(t *testing.T) {
	executor := "s1"
	handled := ""
	be := Backend{
		Leader:          func() string { return "" },
		Unavailable:     func() bool { return true },
		RestoreExecutor: func() string { return executor },
		Handle: func(_ context.Context, key, peer string, _ []byte) (any, error) {
			handled = key + " from " + peer
			return map[string]any{}, nil
		},
	}
	for _, path := range []string{"/backup/restore/instance", "/backup/restore/fence"} {
		handled = ""
		if w := heldBackRequest(New(fakeVerifier{peer: "s1"}, be, nil, nil), http.MethodPost, path); w.Code != 200 || !strings.Contains(handled, path) {
			t.Errorf("%s from the executor: %d %s (handled %q)", path, w.Code, w.Body.String(), handled)
		}
		handled = ""
		if w := heldBackRequest(New(fakeVerifier{peer: "s2"}, be, nil, nil), http.MethodPost, path); w.Code == 200 || handled != "" {
			t.Errorf("%s from a server that is not the executor: %d (handled %q)", path, w.Code, handled)
		}
	}
	// no restore on this server: the old rule
	executor = ""
	handled = ""
	if w := heldBackRequest(New(fakeVerifier{peer: "s1"}, be, nil, nil), http.MethodPost, "/backup/restore/instance"); w.Code == 200 || handled != "" {
		t.Errorf("a call with no restore under way was accepted: %d", w.Code)
	}
	// a call that is not one of the restore stays the leader's
	executor = "s1"
	if w := heldBackRequest(New(fakeVerifier{peer: "s1"}, be, nil, nil), http.MethodPost, "/backup/instance/enable"); w.Code == 200 || handled != "" {
		t.Errorf("the executor made a call that is not the restore's: %d", w.Code)
	}
}

// A server whose first instance the restore of a cluster holds cannot read its catalog and answers a leader call "not yet". The calls that the restore makes after it has
// started the managers again are accepted from its executor all the same, and from nobody else.
func TestAHeldServerAnswersTheExecutorOfAClusterRestore(t *testing.T) {
	executor := "s1"
	handled := ""
	be := Backend{
		Leader:                 func() string { return "" },
		Unavailable:            func() bool { return true },
		RestoreExecutor:        func() string { return "s1" }, // a restore is under way, of whatever kind
		ClusterRestoreExecutor: func() string { return executor },
		Handle: func(_ context.Context, key, peer string, _ []byte) (any, error) {
			handled = key + " from " + peer
			return map[string]any{}, nil
		},
	}
	for _, path := range []string{"/backup/restore/sequences", "/backup/restore/exit"} {
		for _, c := range []struct {
			name, peer, executor string
			code                 int
		}{
			{"the executor", "s1", "s1", http.StatusOK},
			{"another server", "s2", "s1", http.StatusServiceUnavailable},
			{"no restore of the cluster here", "s1", "", http.StatusServiceUnavailable},
		} {
			executor, handled = c.executor, ""
			w := heldBackRequest(New(fakeVerifier{peer: c.peer}, be, nil, nil), http.MethodPost, path)
			if w.Code != c.code || (c.code == http.StatusOK) != strings.Contains(handled, path) {
				t.Errorf("%s, %s: %d %s (handled %q)", path, c.name, w.Code, w.Body.String(), handled)
			}
		}
	}
	// a call that needs the fence of a run still names one
	executor, handled = "s1", ""
	be.Fence = fence.NewRegistry()
	if w := heldBackRequest(New(fakeVerifier{peer: "s1"}, be, nil, nil), http.MethodPost, "/backup/restore/sequences"); w.Code != http.StatusBadRequest || handled != "" {
		t.Errorf("a call without the fence header: %d (handled %q)", w.Code, handled)
	}
}
