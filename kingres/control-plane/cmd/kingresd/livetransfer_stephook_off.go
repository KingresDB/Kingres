// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

// installLiveStepHook does nothing: a step of a live transfer is never held in a product build.
func installLiveStepHook() {}
