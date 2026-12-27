// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcframe"
)

// The journal frame of the runner becomes an event of the mirror.
func TestAJournalFrameIsWrittenToTheJournal(t *testing.T) {
	defer func(d time.Duration) { journalRetry = d }(journalRetry)
	journalRetry = time.Millisecond
	got := make(chan string, 2)
	calls := 0
	s := &DbzSession{mirror: 7, journal: func(_ context.Context, id int64, code, table string, detail any) error {
		if calls++; calls == 1 {
			return errors.New("the metadata database does not answer")
		}
		got <- fmt.Sprint(id, " ", code, " ", table, " ", detail)
		return nil
	}}
	s.handle(&cdcframe.Journal{Code: "zero_date_converted", Table: "src.items", Column: "d"})
	select {
	case g := <-got:
		if want := "7 zero_date_converted src.items map[column:d written:0001-01-01]"; g != want {
			t.Errorf("%q, want %q", g, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the event was not written")
	}
}
