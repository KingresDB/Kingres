// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

import "github.com/KingresDB/Kingres/kingres/control-plane/internal/ops"

func cdcCapabilityHook(*ops.Ops) {}
