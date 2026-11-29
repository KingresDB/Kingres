// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package upgrade

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
)

var errLinuxOnly = errors.New("the upgrade helper runs on Linux only")

// OwnerRootOnly cannot be answered off Linux: the helper never runs there, and a test sets its own CheckOwner.
func OwnerRootOnly(fs.FileInfo) error { return errLinuxOnly }

// ServiceUID is not available off Linux.
func ServiceUID() (int, error) { return 0, errLinuxOnly }

// LockDir is not available off Linux.
func LockDir(string) (func(), error) { return nil, errLinuxOnly }

// LockFile is not available off Linux.
func LockFile(string, string) (func(), error) { return nil, errLinuxOnly }

// ProcessAlive is not available off Linux.
func ProcessAlive(int, string) bool { return false }

// ProcStart is not available off Linux.
func ProcStart(int) string { return "" }

// FreeBytes is not available off Linux.
func FreeBytes(string) (uint64, error) { return 0, errLinuxOnly }

// ConnFromSystemd is not available off Linux.
func ConnFromSystemd() (*net.UnixConn, error) { return nil, errLinuxOnly }

// ServeConn is not available off Linux; the connection is closed.
func (h *Helper) ServeConn(_ context.Context, c *net.UnixConn) { c.Close() }

// openNoFollow opens a file for reading; the caller has checked with Lstat that it is a regular file, and the status of the opened file is checked again.
func openNoFollow(path string) (*os.File, error) { return os.Open(path) }
