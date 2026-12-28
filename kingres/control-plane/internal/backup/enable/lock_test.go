// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package enable_test

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/enable"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// slowInstance keeps the managed settings of one instance from being written until it is released.
type slowInstance struct {
	*fakeInstances
	id               int
	entered, release chan struct{}
}

func (s *slowInstance) UpdateManaged(ctx context.Context, id int, f func(*instance.ManagedSettings) error) error {
	if id == s.id {
		s.entered <- struct{}{}
		<-s.release
	}
	return s.fakeInstances.UpdateManaged(ctx, id, f)
}

// The care of one instance waits for no other: an instance whose write hangs must not delay the start of another, during a failover for one.
func TestEnsureOfOneInstanceDoesNotWaitForAnother(t *testing.T) {
	cfg, lin, m := on(t)
	slow := &slowInstance{fakeInstances: m, id: 101, entered: make(chan struct{}, 1), release: make(chan struct{})}
	first := make(chan error, 1)
	go func() {
		_, err := enable.Ensure(context.Background(), slow, cfg.DataDir, enable.Instance{ID: 101, Lineage: lin})
		first <- err
	}()
	<-slow.entered
	second := make(chan error, 1)
	go func() {
		_, err := enable.Ensure(context.Background(), slow, cfg.DataDir, enable.Instance{ID: 102, Lineage: lin})
		second <- err
	}()
	select {
	case err := <-second:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the second instance waits for the first")
		defer func() { <-second }()
	}
	close(slow.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}
