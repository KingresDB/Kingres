// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"strings"
)

// A struct that holds the replication password, or a statement that carries it, prints as a fixed text whatever the verb: a log call, an error with %v or a test
// failure with %+v or %#v must not be a way for the password to reach a log (rule R4, G3 of the credential store design). The values are still there for the code that
// needs them.

// String implements fmt.Stringer: the first words of the statement and nothing else, since the text may hold a password or a verifier.
func (s Stmt) String() string {
	w := strings.Fields(s.SQL)
	if len(w) > 3 {
		w = w[:3]
	}
	return "Stmt(" + strings.Join(w, " ") + " ...)"
}

// GoString implements fmt.GoStringer.
func (s Stmt) GoString() string { return s.String() }

// String implements fmt.Stringer.
func (s SubscriptionSpec) String() string {
	return fmt.Sprintf("SubscriptionSpec(group %d, role %s, [redacted])", s.Group, s.Role)
}

// GoString implements fmt.GoStringer.
func (s SubscriptionSpec) GoString() string { return s.String() }

// String implements fmt.Stringer.
func (r OutRun) String() string { return fmt.Sprintf("OutRun(transfer %d, [redacted])", r.Identity.ID) }

// GoString implements fmt.GoStringer.
func (r OutRun) GoString() string { return r.String() }

// String implements fmt.Stringer.
func (s RoleSpec) String() string { return fmt.Sprintf("RoleSpec(transfer %d, [redacted])", s.ID) }

// GoString implements fmt.GoStringer.
func (s RoleSpec) GoString() string { return s.String() }
