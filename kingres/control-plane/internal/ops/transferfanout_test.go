// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// hangFanout answers every server at once but "s2", which never answers (it ignores the context, as a stuck connection does until its own timeout).
type hangFanout struct{ release chan struct{} }

func (h hangFanout) Others(context.Context) ([]OtherServer, error) {
	return []OtherServer{{ID: "s1"}, {ID: "s2"}}, nil
}
func (h hangFanout) Apply(_ context.Context, server, _ string, _ any) error {
	if server == "s2" {
		<-h.release
		return errors.New("late")
	}
	return nil
}
func (h hangFanout) Register(context.Context, string, OtherServer) error { return nil }

// One server that does not answer costs the caller the timeout and no more, and the error names what happened. The caller holds the mutex of the leader meanwhile.
func TestApplyTransferSetIsBoundedByTheTimeout(t *testing.T) {
	old := transferFanOutTimeout
	transferFanOutTimeout = 200 * time.Millisecond
	defer func() { transferFanOutTimeout = old }()
	h := hangFanout{release: make(chan struct{})}
	defer close(h.release)
	o := &Ops{Fanout: h}
	start := time.Now()
	err := o.applyTransferSet(context.Background(), instance.TransferRules{Revision: 1}, nil, false)
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the apply held its caller for %s", time.Since(start))
	}
	if err == nil || !strings.Contains(err.Error(), "not every server answered") {
		t.Fatalf("the error does not say that a server did not answer: %v", err)
	}
}
