// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package local

import "errors"

type noProcs struct{}

func osProcTable() ProcTable { return noProcs{} }

var errNoProcs = errors.New("this operating system cannot signal the autoprewarm leader")

func (noProcs) Postmaster(string) (int, error) { return 0, errNoProcs }
func (noProcs) Children(int) ([]Proc, error)   { return nil, errNoProcs }
func (noProcs) Pin(int) (Pinned, error)        { return nil, errNoProcs }
func (noProcs) UID() int                       { return -1 }
