// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradebackend

import (
	"context"
	"fmt"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clusterupgrade"
)

// SettingsPort reads and sets the cluster-level values of settings through the configuration push of phase 13. An empty value means "no value is set at the cluster level":
// reading one that has none gives "", and setting "" removes the override, so that a setting that the upgrade changed goes back to being unset, not to the value it showed.
type SettingsPort interface {
	ClusterValues(ctx context.Context, names []string) (map[string]string, error)
	// Apply sets the values (config.apply, actor "upgrade") and returns when every server holds them.
	Apply(ctx context.Context, values map[string]string) error
}

// PrimariesPort is the restore of the preferred primaries.
type PrimariesPort interface {
	// Displaced says whether a group runs on a server other than its preferred one although that server has a ready standby of it.
	Displaced(ctx context.Context) (bool, error)
	Restore(ctx context.Context) error
}

// OperatorImpl is the Operator: it joins the ports and the functions that kingresd gives. A port that is nil answers ErrNotWired with its name.
type OperatorImpl struct {
	Settings   SettingsPort
	Visibility VisibilityPort
	Primaries  PrimariesPort
	Start      func(ctx context.Context, taskID int64, in clusterupgrade.Input) error
	Point      func(ctx context.Context) error
	Migrate    func(ctx context.Context) (int, error)
	Extensions func(ctx context.Context, in clusterupgrade.Input) error
}

var _ Operator = OperatorImpl{}

func notWired(what string) error { return fmt.Errorf("%w: %s", ErrNotWired, what) }

func (o OperatorImpl) RecordStart(ctx context.Context, id int64, in clusterupgrade.Input) error {
	if o.Start == nil {
		return notWired("the audit of the start")
	}
	return o.Start(ctx, id, in)
}

func (o OperatorImpl) RestorePoint(ctx context.Context) error {
	if o.Point == nil {
		return notWired("the restore point")
	}
	return o.Point(ctx)
}

func (o OperatorImpl) ReadSettings(ctx context.Context, names []string) (map[string]string, error) {
	if o.Settings == nil {
		return nil, notWired("the configuration push")
	}
	return o.Settings.ClusterValues(ctx, names)
}

func (o OperatorImpl) WriteSettings(ctx context.Context, v map[string]string) error {
	if o.Settings == nil {
		return notWired("the configuration push")
	}
	return o.Settings.Apply(ctx, v)
}

func (o OperatorImpl) SwitchVisibilityOff(ctx context.Context) error {
	if o.Visibility == nil {
		return notWired("the atomic visibility modes")
	}
	return o.Visibility.SetOff(ctx)
}

func (o OperatorImpl) RestoreVisibility(ctx context.Context) ([]string, error) {
	if o.Visibility == nil {
		return nil, notWired("the atomic visibility modes")
	}
	return o.Visibility.Restore(ctx)
}

func (o OperatorImpl) MigrateSystem(ctx context.Context) (int, error) {
	if o.Migrate == nil {
		return 0, notWired("the migration of the system database")
	}
	return o.Migrate(ctx)
}

func (o OperatorImpl) UpdateExtensions(ctx context.Context, in clusterupgrade.Input) error {
	if o.Extensions == nil {
		return notWired("the update of the extensions")
	}
	return o.Extensions(ctx, in)
}

func (o OperatorImpl) PrimariesDisplaced(ctx context.Context) (bool, error) {
	if o.Primaries == nil {
		return false, notWired("the displaced primaries")
	}
	return o.Primaries.Displaced(ctx)
}

func (o OperatorImpl) RestorePrimaries(ctx context.Context) error {
	if o.Primaries == nil {
		return notWired("the restore of the preferred primaries")
	}
	return o.Primaries.Restore(ctx)
}
