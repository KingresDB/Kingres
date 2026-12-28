// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"io/fs"
	"os"
	"time"
)

const (
	removeTries = 40
	removePause = 50 * time.Millisecond
)

// removeTree is os.RemoveAll for an instance directory. Other parts of kingresd write small files into the directory of an instance (its role, its
// trust, its settings), and one that is written while the directory is being deleted makes the deletion end with "directory not empty". The deletion is
// then repeated for up to two seconds; every other error is returned at once.
func (m *Manager) removeTree(dir string) error {
	rm := os.RemoveAll
	if m.fsRemoveAll != nil {
		rm = m.fsRemoveAll
	}
	for try := 1; ; try++ {
		err := rm(dir)
		// ENOTEMPTY and EEXIST are both fs.ErrExist
		if err == nil || !errors.Is(err, fs.ErrExist) || try == removeTries {
			return err
		}
		time.Sleep(removePause)
	}
}
