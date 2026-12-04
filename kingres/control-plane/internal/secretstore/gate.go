// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import "sync/atomic"

// The stored LDAP bind password (phase 16, increment 9b) is held out of 0.3.0 (owner decision of 2026-12-04, revising R-P16-1): PostgreSQL writes the matched
// line of pg_hba.conf, ldapbindpasswd included, to its log when a login fails. The real fix (design option (c), ldap_password_hook with an encrypted value) is
// planned for 0.3.1. All the code of the store stays; this is the one gate. Release 0.3.1 flips the default below.
var storedPasswordOn atomic.Bool

// StoredPasswordAvailable tells whether the stored LDAP bind password may be used: its operations, a rule that names a reference, and the write of ldapbindpasswd
// by the renderer. False in 0.3.0.
func StoredPasswordAvailable() bool { return storedPasswordOn.Load() }

// SetStoredPasswordAvailable changes the gate and returns a function that restores it (for the tests of the store, which need it on, and for the tests of the hold-out).
func SetStoredPasswordAvailable(on bool) (restore func()) {
	old := storedPasswordOn.Swap(on)
	return func() { storedPasswordOn.Store(old) }
}

// HeldOutMessage is what every refusal says while the gate is closed.
const HeldOutMessage = "Storing an LDAP bind password is not available in this release; it is planned for 0.3.1. Use simple bind or search and bind with an anonymous search."
