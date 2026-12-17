// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package mcpserver

import (
	"fmt"
	"os"
	"syscall"
)

// checkSecretMode has nothing to check on Windows. The access to a file there is its access control list, and the
// standard library cannot read it (reading it needs the Windows security API, which this program does not use), so the
// MCP server does NOT check who can read the file or the directory: give --secret-dir a folder that only your user
// account can open (the default permissions of a folder in your profile do that) and see docs/guide/mcp.md.
func checkSecretMode(string, os.FileInfo) error { return nil }

// checkSecretLinks refuses a file with more than one hard link (NTFS has them too).
func checkSecretLinks(f *os.File) error {
	var d syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &d); err != nil {
		return fmt.Errorf("cannot be read")
	}
	if d.NumberOfLinks > 1 {
		return fmt.Errorf("the file has more than one hard link; use a file with one name")
	}
	return nil
}
