// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package monitor

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func readOnlyErr() error {
	return fmt.Errorf("updating: %w", &pgconn.PgError{Code: "25006", Message: "cannot execute INSERT in a read-only transaction"})
}

func TestIsReadOnly(t *testing.T) {
	if !IsReadOnly(readOnlyErr()) {
		t.Error("25006 is not seen as read-only")
	}
	if IsReadOnly(&pgconn.PgError{Code: "42P01"}) || IsReadOnly(errors.New("x")) || IsReadOnly(nil) {
		t.Error("another error is seen as read-only")
	}
}

// A standby home instance refuses the writes of every round: the monitor says so once, not every 3 s as a failure
// of "updating alerts", and says when the database is writable again.
func TestReadOnlyIsLoggedOncePerSpell(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	var n readOnlyNote
	for i := 0; i < 5; i++ {
		if !n.note(log, readOnlyErr()) {
			t.Fatal("a read-only refusal was not taken")
		}
	}
	if c := strings.Count(buf.String(), "is a standby"); c != 1 {
		t.Errorf("logged %d times in 5 rounds, want 1:\n%s", c, buf.String())
	}
	if n.note(log, errors.New("other")) {
		t.Error("another error was taken as read-only")
	}
	n.note(log, nil)
	if !strings.Contains(buf.String(), "writable again") {
		t.Errorf("no note that it is writable again:\n%s", buf.String())
	}
	buf.Reset()
	n.note(log, readOnlyErr())
	if !strings.Contains(buf.String(), "is a standby") {
		t.Error("a second spell is not logged")
	}
}
