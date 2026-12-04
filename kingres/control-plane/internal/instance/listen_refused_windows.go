// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package instance

import (
	"errors"
	"syscall"
)

// wsaeconnrefused is WSAECONNREFUSED: on Windows a refused connection is that number, not the Errno that syscall.ECONNREFUSED names.
const wsaeconnrefused = syscall.Errno(10061)

// isConnRefused says whether err is a refused connection.
func isConnRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, wsaeconnrefused)
}
