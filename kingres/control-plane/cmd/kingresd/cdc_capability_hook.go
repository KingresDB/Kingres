// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build kingres_testhooks

package main

import (
	"context"
	"os"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"
)

// A cluster test of the native PostgreSQL mirror has no optional package of change data capture installed, which the real gate of cdc.enabled asks for on every server:
// KINGRES_TEST_CDC_CAPABILITY=1 makes every server report the capability. Only a build with the tag kingres_testhooks has this code.
func cdcCapabilityHook(o *ops.Ops) {
	if os.Getenv("KINGRES_TEST_CDC_CAPABILITY") == "1" {
		o.CdcCapability = func(context.Context) ([]string, []string, error) { return nil, nil, nil }
	}
}
