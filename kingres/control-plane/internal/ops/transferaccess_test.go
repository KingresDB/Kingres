// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
)

// A failed read of the other servers is an error of the apply: a set that reached this server only must not look applied (the start stops, the keeper tries again).
func TestApplyTransferSetReturnsAFailedReadOfTheServers(t *testing.T) {
	o := &Ops{ServerHost: "s1", Fanout: &listFan{err: errors.New("the system database is not reachable")}}
	err := o.applyTransferSet(context.Background(), instance.TransferRules{}, nil, false)
	if err == nil || !strings.Contains(err.Error(), "other servers could not be read") {
		t.Fatalf("%v", err)
	}
	// an empty list of servers is fine
	o = &Ops{ServerHost: "s1", Fanout: &listFan{}}
	if err := o.applyTransferSet(context.Background(), instance.TransferRules{}, nil, false); err != nil {
		t.Fatal(err)
	}
}
