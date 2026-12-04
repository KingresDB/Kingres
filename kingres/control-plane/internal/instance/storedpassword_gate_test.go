// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import "github.com/KingresDB/Kingres/kingres/control-plane/internal/secretstore"

// The stored LDAP bind password is held out of 0.3.0 (secretstore/gate.go). The tests of the store and of everything built on it run with the gate open, as
// release 0.3.1 will have it; the tests of the hold-out close it for their own run.
func init() { secretstore.SetStoredPasswordAvailable(true) }
