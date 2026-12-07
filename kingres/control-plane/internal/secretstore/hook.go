// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// The reference that pg_hba.conf carries in ldapbindpasswd (release 0.3.1, design 2 of docs/design/ldap-password-hook-0.3.1.md). It is not a password: the library
// kingres_ldap_password (contrib/kingres_ldap_password) sees it through ldap_password_hook and opens the sealed active slot of the named secret, so no clear
// password is in the file, in a base backup, in pg_hba_file_rules or in the log line that PostgreSQL writes for a failed login.
//
//	kingres-ldap-ref:1:<name>:<32 hex digits>
//
// The digits are the first 16 bytes of the SHA-256 of the canonical tuple of the secret (Tuple.Canonical): the library refuses a secret whose tuple does not hash
// to them, so a secret is used only for the destination the rule was rendered for.
const HookMarkerPrefix = "kingres-ldap-ref:1:"

// HookMarker returns the reference for a secret and its canonical tuple.
func HookMarker(id, canonicalTuple string) string {
	sum := sha256.Sum256([]byte(canonicalTuple))
	return HookMarkerPrefix + id + ":" + hex.EncodeToString(sum[:16])
}

// IsHookMarker reports whether the text is a reference of the shape HookMarker makes (the name is a safe name and the digits are 32 lower-case hex digits).
func IsHookMarker(s string) bool {
	rest, ok := strings.CutPrefix(s, HookMarkerPrefix)
	if !ok {
		return false
	}
	id, digits, ok := strings.Cut(rest, ":")
	if !ok || !ValidID(id) || len(digits) != 32 {
		return false
	}
	for _, c := range digits {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
