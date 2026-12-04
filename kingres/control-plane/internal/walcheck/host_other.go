// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package walcheck

import "errors"

// SystemHost on a system other than Linux: there is no WAL root there, the directory never exists.
type SystemHost struct {
	Image     bool
	Mountinfo string
}

// NewSystemHost returns the host of a system without a WAL root.
func NewSystemHost() SystemHost { return SystemHost{} }

func (SystemHost) InContainer() bool                { return false }
func (SystemHost) ServiceUID() int                  { return 0 }
func (SystemHost) SELinuxEnforcing() bool           { return false }
func (SystemHost) Open(string) (Facts, bool, error) { return Facts{}, false, nil }
func (SystemHost) Mounts() ([]Mount, error)         { return nil, nil }
func (SystemHost) List(string) ([]string, error)    { return nil, nil }
func (SystemHost) ReadFile(string) ([]byte, error) {
	return nil, errors.New("no WAL root on this system")
}
func (SystemHost) Probe(string) error { return errors.New("no WAL root on this system") }
