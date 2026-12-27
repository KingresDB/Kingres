// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/tablerestore"
)

func TestTheDetailOfARestoreSaysThatObjectsWereLeftOut(t *testing.T) {
	rep := tablerestore.Report{Tables: []tablerestore.TableReport{{Rows: 7}}}
	if d := restoredDetail(rep, "b1", 4); d != "restored 1 table(s), 7 rows, from b1" {
		t.Fatal(d)
	}
	rep.Tables[0].LeftOut = []string{"a", "b"}
	if d := restoredDetail(rep, "b1", 4); !strings.Contains(d, "2 object(s) were NOT made again") || !strings.Contains(d, "kingres-cli backup restore show 4") {
		t.Fatal(d)
	}
}
