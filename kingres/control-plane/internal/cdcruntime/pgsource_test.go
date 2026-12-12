// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcruntime

import (
	"context"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsource"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/transferconn"
)

func TestTestPGSourceMapsTheProbe(t *testing.T) {
	use := func(_ context.Context, id int64) (cdcstore.Source, cdcsource.Secrets, error) {
		return cdcstore.Source{ID: id, Name: "s", Kind: "postgres", Host: "db.example", Port: 5432, Database: "d", User: "u", SSLMode: "verify-full"},
			cdcsource.Secrets{cdcsource.SecretPassword: []byte("pw"), cdcsource.SecretRootCertificate: []byte("pem")}, nil
	}
	var got transferconn.Connection
	var gotSec transferconn.Secrets
	probe := func(_ context.Context, c transferconn.Connection, s transferconn.Secrets, _ time.Duration) transferconn.ProbeResult {
		got, gotSec = c, s
		return transferconn.ProbeResult{Code: transferconn.CodeWalLevel, Version: 180007,
			Checks: []transferconn.Check{{Name: transferconn.CheckConnect, OK: true}, {Name: transferconn.CheckWalLevel, OK: false}}}
	}
	res, err := TestPGSource(context.Background(), probe, use, cdcstore.Source{ID: 7})
	if err != nil {
		t.Fatal(err)
	}
	if got.Purpose != transferconn.PurposeSource || got.Host != "db.example" || got.SSLMode != "verify-full" || string(gotSec[transferconn.SecretPassword]) != "pw" ||
		string(gotSec[transferconn.SecretRootCertificate]) != "pem" {
		t.Errorf("the probe got %+v", got)
	}
	if res.Code != "wal_level_not_logical" || res.ServerVersion == nil || *res.ServerVersion != "18.7" || len(res.Checks) != 2 || res.Checks[1].OK {
		t.Errorf("the answer is %+v", res)
	}
}
