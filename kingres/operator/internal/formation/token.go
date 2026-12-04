// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package formation holds the pure parts of the formation procedure of design
// section 13 (standard library only, so that the one-shot Job does not carry
// the controller libraries). This increment has the derivation of the setup
// token; the procedure itself (13.1) is the next increment.
package formation

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// MinKeyLength is the least length of the formation key (the base64 of 32
// bytes is 44 characters; 43 without the padding).
const MinKeyLength = 43

// SetupToken is the setup token of a server (design 13.2):
//
//	hex( SHA-256( "kingres-setup-token/1" 0x00 key 0x00 server-id ) )
//
// key is the text of the formation key; trailing newlines are removed, as the
// shell of the chart's init container does with $(cat file). The init container
// of the chart computes the same value with sha256sum, and the test of the
// chart compares the two on the same fixed vector as the test of this package.
// The token is valid only on its own server (the id is in the hash) and only
// while that server is uninitialized.
func SetupToken(key, serverID string) string {
	key = strings.TrimRight(key, "\n")
	h := sha256.New()
	h.Write([]byte("kingres-setup-token/1\x00"))
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write([]byte(serverID))
	return hex.EncodeToString(h.Sum(nil))
}
