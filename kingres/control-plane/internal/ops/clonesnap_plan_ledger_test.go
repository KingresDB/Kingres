// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
)

// The plan of a clone refuses a database that has the ledger extension, as the task does after it has closed the source and copied it.
func TestLiveLedgerRefusal(t *testing.T) {
	with := `{"registry":{"sharding_enabled":true,"ledger_mode":"opt-in"},"extensions":{"` + extguard.Ledger + `":"0.3","plpgsql":"1.0"}}`
	n, refused := liveLedgerRefusal(with)
	if !refused || n.Code != "ledger_in_use" || n.Detail == "" {
		t.Fatalf("a database with the ledger must be refused: %+v %v", n, refused)
	}
	for _, doc := range []string{
		`{"registry":{"sharding_enabled":true},"extensions":{"plpgsql":"1.0"}}`,
		`{}`,
		`not json`,
	} {
		if _, refused := liveLedgerRefusal(doc); refused {
			t.Errorf("%s must not be refused", doc)
		}
	}
}
