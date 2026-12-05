// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package secretstore

import (
	"errors"
	"syscall"
	"time"
)

// Windows reports a sharing violation (or an access denial) for a file that another process still holds open for a moment, typically a virus scanner that has
// just seen the new file. Such a failure goes away by itself, so a rename or a removal is tried again for a bounded time (about 1.5 s); any other error, and an
// error that lasts, is returned as it is.
const (
	retryTries = 60
	retryPause = 25 * time.Millisecond
)

func busy(err error) bool {
	var en syscall.Errno
	if !errors.As(err, &en) {
		return false
	}
	switch en {
	case 5, 32, 33: // ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION, ERROR_LOCK_VIOLATION
		return true
	}
	return false
}

func retryBusy(op func() error) error {
	err := op()
	for i := 0; i < retryTries && err != nil && busy(err); i++ {
		time.Sleep(retryPause)
		err = op()
	}
	return err
}
