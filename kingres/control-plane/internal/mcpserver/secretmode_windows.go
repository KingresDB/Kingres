// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build windows

package mcpserver

import "os"

// checkSecretMode has nothing to check on Windows, where the access of a file is its access list and not its mode:
// the guide asks for a secret directory that only the user can open.
func checkSecretMode(os.FileInfo) error { return nil }
