// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package instance

import "errors"

// defaultProcView knows nothing where there is no /proc: no lock file is removed.
type defaultProcView struct{}

func (defaultProcView) Info(int) (procInfo, error) {
	return procInfo{}, errors.New("no process information on this system")
}

func (defaultProcView) SameCwd(int, string) (bool, bool) { return false, false }

// defaultShmView knows nothing here: a named segment cannot be looked up, so the veto stands.
type defaultShmView struct{}

func (defaultShmView) Attached(uint64, uint64) (bool, error) {
	return false, errors.New("no shared memory information on this system")
}
