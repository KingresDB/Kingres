// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/setup"
)

// roleSyncEvery is how often a server without a lease manager looks whether an instance still waits for its group.
const roleSyncEvery = 5 * time.Second

// startRoleSync gives the instances of a server that runs no lease manager their group (issue 108). The role file of an instance made by cluster.init says
// group -1 ("the catalog tells"), and the catalog's rows reach the role files in cluster.Service.SyncRoles, which the lease manager calls with every read of the
// topology. Without an internal API (a single node that does not set internal-listen, which is the container image's default) startLeases starts nothing, so
// nothing ever called SyncRoles and the group of the instance stayed unknown: the switch-on of native backup (and everything else that needs the group of an
// instance) refused the instance. The loop below ends its work once every instance has a group; it runs only where the lease manager does not.
func startRoleSync(d *haDeps) error {
	if !d.Svc.Enabled() || d.Cfg.InternalListen != "" || d.BG == nil {
		return nil // with an internal API the lease manager reads the catalog and syncs the roles
	}
	read := func(ctx context.Context) ([]cluster.CatalogRow, error) { return readCatalogRows(ctx, d.Svc) }
	sync := func(rows []cluster.CatalogRow) { d.Svc.SyncRoles(d.ServerHost, rows) }
	d.WG.Add(1)
	go func() {
		defer d.WG.Done()
		onErr := roleReadErrLogger(d.Log)
		t := time.NewTicker(roleSyncEvery)
		defer t.Stop()
		for {
			syncRolesOnce(d.BG, func() bool { return d.Node.State() == setup.Clustered }, func() bool { return anyGroupUnknown(d.Svc.LocalInstances()) }, read, sync, d.AfterRoles, onErr)
			select {
			case <-d.BG.Done():
				return
			case <-t.C:
			}
		}
	}()
	return nil
}

// anyGroupUnknown tells whether an instance waits for the group that the catalog names.
func anyGroupUnknown(locals []cluster.LocalInstance) bool {
	for _, li := range locals {
		if li.Role.Group == instance.GroupUnknown {
			return true
		}
	}
	return false
}

// syncRolesOnce is one pass of the loop: when the node is clustered and an instance has no group, it reads the catalog, syncs the role files and runs the hook
// that completes what waited for the group (the archive of the instance). It does nothing otherwise, so a settled server costs nothing.
func syncRolesOnce(ctx context.Context, clustered, waiting func() bool, read func(context.Context) ([]cluster.CatalogRow, error), sync func([]cluster.CatalogRow), after func(context.Context), onReadErr func(error)) {
	if !clustered() || !waiting() {
		return
	}
	rows, err := read(ctx)
	if err != nil {
		if onReadErr != nil {
			onReadErr(err)
		}
		return // the catalog does not answer yet: the next pass asks again
	}
	sync(rows)
	if after != nil {
		after(ctx)
	}
}

// roleReadErrLogger returns the function that logs a failing catalog read of the role sync (issue 108: a catalog that never answers kept the group of an instance
// unknown with no trace). It logs at Warn when the error text changes and, for the same error, once in roleReadErrRepeat passes, so a 5 s loop does not flood the log.
func roleReadErrLogger(log *slog.Logger) func(error) {
	if log == nil {
		return nil
	}
	last, count := "", 0
	return func(err error) {
		msg := err.Error()
		if msg != last {
			last, count = msg, 0
		}
		if count%roleReadErrRepeat == 0 {
			log.Warn("the role sync cannot read the catalog; the group of an instance stays unknown until it answers", "error", msg, "passes", count+1)
		}
		count++
	}
}

// roleReadErrRepeat is how many passes of an unchanged error pass between two log lines (one a minute at the 5 s interval).
const roleReadErrRepeat = 12
