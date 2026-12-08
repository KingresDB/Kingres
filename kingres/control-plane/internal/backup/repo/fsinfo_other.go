// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package repo

import (
	"errors"
	"os"
)

var errNoFSInfo = errors.New("file system information is read on Linux only")

// StatFS is not available outside Linux, where the product runs; the checks of a directory repository then report that they cannot be made.
func StatFS(string) (FSInfo, error) { return FSInfo{}, errNoFSInfo }

// IsMountPoint is not available outside Linux.
func IsMountPoint(string) (bool, error) { return false, errNoFSInfo }

func openMountinfo() (*os.File, error) { return nil, errNoFSInfo }

// syncFS has nothing to call outside Linux; the objects are flushed one by one there.
func syncFS(string) error { return nil }
