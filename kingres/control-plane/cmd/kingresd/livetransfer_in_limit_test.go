// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestAConnectionLimitIsNamedInTheDetailOfTheTransfer(t *testing.T) {
	e := &roleLimitError{role: "app", limit: 2, err: errors.New("could not connect to node 127.0.0.3")}
	if got := codeOf(fmt.Errorf("copy: %w", e)); !strings.Contains(got, "CONNECTION LIMIT 2") || !strings.Contains(got, "app") {
		t.Fatalf("detail: %s", got)
	}
	if !refusedConnection(e) || refusedConnection(errors.New("duplicate key value violates unique constraint")) {
		t.Fatal("which failures are of a session that was refused")
	}
}
