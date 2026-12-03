// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !kingres_testhooks

package main

// upgradeHelperSocket is the socket of the helper of this server: the default one (helperclient.DefaultSocket).
func upgradeHelperSocket(string) string { return "" }
