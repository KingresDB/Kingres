// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/credsvc"
)

type noMapGroupConnector struct{ serviceConns int }

func (n *noMapGroupConnector) ServiceConn(context.Context, string) (*pgx.Conn, error) {
	n.serviceConns++
	return nil, errors.New("the home instance must not be read for the records")
}

func (n *noMapGroupConnector) MapGroupCopyConn(context.Context, string) (*pgx.Conn, bool, error) {
	return nil, true, cluster.ErrNoMapGroupInstance
}

// A server that runs no instance of the map group answers "not hosted" to the reader of the records (the other checks of the push stand); it does not read the empty
// tables of its home instance, which made every push to it fail with 422 no_record.
func TestRecordsOfAServerWithoutTheMapGroupAreNotHosted(t *testing.T) {
	conn := &noMapGroupConnector{}
	o := &Ops{Service: conn}
	rd := credReader{credsvc.PGRecords{Run: o.asSystemCopy}}
	_, _, err := rd.Get(context.Background(), "backup.repokey/1")
	if !errors.Is(err, credsvc.ErrRecordsNotHosted) {
		t.Fatalf("err = %v, want ErrRecordsNotHosted", err)
	}
	if conn.serviceConns != 0 {
		t.Fatal("the home instance was read")
	}
}
