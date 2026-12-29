// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"testing"
)

func publishedDeps(d *haDeps) *failoverDeps {
	fd := &failoverDeps{}
	fd.publish(d)
	return fd
}

// Code that runs before the features of high availability are all made is told "not ready": not that there is nothing to lock, unfreeze or wait for.
func TestAReaderBeforeThePublicationIsNotReady(t *testing.T) {
	ctx := context.Background()
	fd := &failoverDeps{}
	m, err := newMapFailover(tempDir(t), nil, "s1", slog.New(slog.DiscardHandler), fd, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ports := &mapPorts{m: m}
	_, lockErr := m.lifecycleLock(ctx)
	_, plan := ports.Standbys(ctx)
	_, epochs := groupEpochs(fd)(ctx)
	for name, err := range map[string]error{
		"lifecycle lock": lockErr, "unfreeze": m.unfreezeLocal(), "freeze": ports.FreezeLocal(ctx, 0), "standbys": plan, "group epochs": epochs,
	} {
		if err == nil {
			t.Errorf("%s: allowed before the publication", name)
		}
	}
	if got := m.localStandbyState(ctx); got != "unknown" {
		t.Errorf("the standby state: %q", got)
	}
	fd.publish(&haDeps{})
	if _, err := m.lifecycleLock(ctx); err != nil {
		t.Errorf("after the publication: %v", err)
	}
	if err := m.unfreezeLocal(); err != nil {
		t.Errorf("after the publication: %v", err)
	}
}
