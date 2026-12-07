// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import "sync/atomic"

// The stored LDAP bind password (phase 16, increment 9b) was held out of 0.3.0 (owner decision of 2026-12-04, ADR 0062): PostgreSQL writes the matched line of
// pg_hba.conf, ldapbindpasswd included, to its log when a login fails. Release 0.3.1 ships the real fix (design option (c)): pg_hba.conf carries a reference
// (HookMarker), and the library kingres_ldap_password gives the password to the server at login through ldap_password_hook, so no clear password is written
// anywhere (docs/design/ldap-password-hook-0.3.1.md). The gate stays as the one switch: it is open by default now, and the tests of the hold-out close it.
var storedPasswordOff atomic.Bool

// StoredPasswordAvailable tells whether the stored LDAP bind password may be used: its operations, a rule that names a reference, and the write of the reference
// by the renderer. True from 0.3.1.
func StoredPasswordAvailable() bool { return !storedPasswordOff.Load() }

// SetStoredPasswordAvailable changes the gate and returns a function that restores it (for the tests of the hold-out, which close it).
func SetStoredPasswordAvailable(on bool) (restore func()) {
	old := storedPasswordOff.Swap(!on)
	return func() { storedPasswordOff.Store(old) }
}

// HeldOutMessage is what every refusal says while the gate is closed (a build that has the library left out, and the tests).
const HeldOutMessage = "Storing an LDAP bind password is not available in this release; it is planned for 0.3.1. Use simple bind or search and bind with an anonymous search."
