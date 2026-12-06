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
