// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package walcheck

import (
	"fmt"
	"os"
	"path/filepath"
)

// Local is the check and the preparation of the WAL root on this machine (the body of POST /wal/check and POST /wal/prepare, and what the setup and the
// join of a server run on themselves).
type Local struct {
	Host Host
	// Write replaces the writing of the root marker (tests); nil writes the file atomically in the root.
	Write func(path string, data []byte) error
}

// NewLocal is the Local of this machine.
func NewLocal() Local { return Local{Host: NewSystemHost()} }

// Check runs the checks of the design.
func (l Local) Check(o Options) Result { return Check(l.Host, o) }

// Prepare runs the checks again and, when they pass, writes the root marker of this cluster and server (a root marker of a reset server is rewritten).
// A second call finds the root prepared and changes nothing. It never changes an owner: the ownership rule of the package does that.
func (l Local) Prepare(o Options) (Result, error) {
	r := Check(l.Host, o)
	if !r.OK() {
		return r, nil
	}
	if o.ClusterID == "" || o.ServerID == "" {
		return r, fmt.Errorf("walcheck: the root marker needs the cluster and the server")
	}
	want := []byte(MarkerText(o.ClusterID, o.ServerID))
	p := filepath.Join(Root, RootMarker)
	if b, err := l.Host.ReadFile(p); err == nil && string(b) == string(want) {
		return r, nil
	}
	w := l.Write
	if w == nil {
		w = writeFileAtomic
	}
	if err := w(p, want); err != nil {
		return r, fmt.Errorf("walcheck: writing the root marker: %w", err)
	}
	return r, nil
}

func writeFileAtomic(p string, data []byte) error {
	tmp := p + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // fixed name in the WAL root
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
