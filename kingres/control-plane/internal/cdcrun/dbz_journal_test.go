// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"fmt"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
)

// The journal frame of the runner becomes an event of the mirror.
func TestAJournalFrameIsWrittenToTheJournal(t *testing.T) {
	var got string
	s := &DbzSession{mirror: 7, journal: func(_ context.Context, id int64, code, table string, detail any) error {
		got = fmt.Sprint(id, " ", code, " ", table, " ", detail)
		return nil
	}}
	s.handle(&cdcframe.Journal{Code: "zero_date_converted", Table: "src.items", Column: "d"})
	if want := "7 zero_date_converted src.items map[column:d written:0001-01-01]"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}
