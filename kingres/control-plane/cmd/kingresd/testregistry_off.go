// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import (
	"log/slog"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

// testRegistry is the registry of the test hook: in a binary built without the tag kingres_testhooks (every release) there is none, whatever the environment says.
func testRegistry(*slog.Logger) (*extregistry.Registry, string) { return nil, "" }
