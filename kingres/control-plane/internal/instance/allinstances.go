// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
)

// AllIDs is IDs for a caller that draws a conclusion from what is missing ("this server keeps no instance of the group"): it answers an
// error when that cannot be known. That is when the directory of the instances cannot be read, when a directory holds an instance that cannot
// be told to be ours, and when the role of an instance cannot be read or does not name its group yet.
func (m *Manager) AllIDs() ([]int, error) {
	entries, err := os.ReadDir(m.root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("instance: the instances of this server cannot be listed: %w", err)
	}
	var ids []int
	for _, e := range entries {
		id, err := strconv.Atoi(e.Name())
		if err != nil || id < 1 {
			continue
		}
		if _, err := m.Managed(id); err != nil {
			dir := filepath.Join(m.root, e.Name())
			for _, sign := range []string{MarkerName, RoleFileName, filepath.Join("pgdata", "PG_VERSION")} {
				if _, serr := os.Lstat(filepath.Join(dir, sign)); !errors.Is(serr, fs.ErrNotExist) {
					return nil, fmt.Errorf("instance: directory %d holds an instance that cannot be read: %w", id, err)
				}
			}
			continue
		}
		r, _, err := m.RoleOf(id)
		if err != nil {
			return nil, err
		}
		if r.Group == GroupUnknown {
			return nil, fmt.Errorf("instance: the group of instance %d (directory %s) is not known: it is written once this server has read it from the catalog; an instance that was never part of a group has to be removed from the server", id, filepath.Join(m.root, e.Name()))
		}
		ids = append(ids, id)
	}
	sort.Ints(ids)
	return ids, nil
}
