// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"fmt"
	"os"
	"strconv"
)

// OpenAudit opens the audit log for appending. When the file is larger than maxBytes it is first rotated: audit.log.1 is the newest old file, and at most
// keep old files stay (review M5). Every connection is a process, so the check is made at every open; two processes that rotate at once lose at most
// one old file.
func OpenAudit(path string, maxBytes int64, keep int, lock func() (func(), error)) (*os.File, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode().IsRegular() && fi.Size() > maxBytes && lock != nil {
		// only one process rotates: the others skip it, and the size is read again under the lock (review N2)
		if unlock, err := lock(); err == nil {
			defer unlock()
		} else {
			return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		}
		if fi, err = os.Lstat(path); err != nil || fi.Size() <= maxBytes {
			return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		}
		for i := keep; i >= 1; i-- {
			from := path
			if i > 1 {
				from = path + "." + strconv.Itoa(i-1)
			}
			to := path + "." + strconv.Itoa(i)
			if _, err := os.Lstat(from); err == nil {
				if i == keep {
					os.Remove(to)
				}
				if err := os.Rename(from, to); err != nil {
					return nil, fmt.Errorf("the audit log cannot be rotated: %w", err)
				}
			}
		}
	}
	return os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
}

// ReopenWriter opens the file again for every write and closes it: a helper that lives for an install of many minutes writes its end line into the file that
// has that name then, not into one that was rotated away in the meantime (review P1).
type ReopenWriter struct {
	Open func() (*os.File, error)
}

// Write implements io.Writer.
func (w ReopenWriter) Write(p []byte) (int, error) {
	f, err := w.Open()
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Write(p)
}
