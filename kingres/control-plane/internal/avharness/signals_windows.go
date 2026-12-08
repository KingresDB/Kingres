// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package avharness

import "errors"

const signalsSupported = false

var errNoSignals = errors.New("avharness: process signals are not available on Windows; the cluster tests run in WSL")

func killProcess(int) error { return errNoSignals }
func stopProcess(int) error { return errNoSignals }
func contProcess(int) error { return errNoSignals }

func descendants(pid int) []int { return []int{pid} }
