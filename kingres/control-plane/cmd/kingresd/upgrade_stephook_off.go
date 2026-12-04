// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

// installUpgradeStepHook does nothing: the step of a run is never held in a product build.
func installUpgradeStepHook(string) {}
