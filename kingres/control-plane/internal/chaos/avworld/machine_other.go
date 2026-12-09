// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package avworld

import (
	"errors"
	"os"
)

func fallocate(*os.File, int64) error { return errors.New("fallocate is available only on linux") }
func abortProcess(int) error          { return errors.New("SIGABRT is available only on linux") }

// checkBenchOwner: there is no sudo outside linux.
func checkBenchOwner(string) error { return nil }
