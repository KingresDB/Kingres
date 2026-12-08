// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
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
