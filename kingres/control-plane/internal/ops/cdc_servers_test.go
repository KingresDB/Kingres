// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
)

type cdcFan struct {
	Fanout
	reports map[string]api.CdcServer
}

func (f cdcFan) Others(context.Context) ([]OtherServer, error) {
	return []OtherServer{{ID: "s3"}, {ID: "s2"}}, nil
}

func (f cdcFan) CdcHost(_ context.Context, s string) (api.CdcServer, error) {
	r, ok := f.reports[s]
	if !ok {
		return api.CdcServer{}, errors.New("unreachable")
	}
	return r, nil
}

// listCdcServers was answered 503 runner_unavailable on every build (nothing set the runtime's ServersFn): this server's report comes first, the others follow in order of
// their ids, and a server that cannot be asked is listed with every member null and no runner (the contract: a value that the server did not report is null).
func TestCdcServersReportsEveryServer(t *testing.T) {
	v := "0.5.3+pg18-1"
	o := &Ops{ServerHost: "s1", CdcHost: func() api.CdcServer { return api.CdcServer{PackageVersion: &v, Runners: []int64{7}} }}
	o.Fanout = cdcFan{reports: map[string]api.CdcServer{"s2": {ServerID: "wrong"}}}
	got, err := o.CdcServers(context.Background())
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].ServerID != "s1" || got[0].PackageVersion == nil || *got[0].PackageVersion != v || len(got[0].Runners) != 1 || got[0].Runners[0] != 7 {
		t.Fatalf("this server first: %+v", got[0])
	}
	if got[1].ServerID != "s2" || got[1].Runners == nil {
		t.Fatalf("the report of a server carries the id it was asked as, and no null runner list: %+v", got[1])
	}
	if got[2].ServerID != "s3" || !got[2].Unreported || got[1].Unreported || got[2].PackageVersion != nil || got[2].Runtime != nil || got[2].Runners == nil || len(got[2].Runners) != 0 {
		t.Fatalf("an unreachable server is all null: %+v", got[2])
	}
	// a server without a report function answers an empty report, not a failure
	if st := (&Ops{ServerHost: "x"}).CdcHostLocal(context.Background()); st.ServerID != "x" || st.Runners == nil {
		t.Fatalf("%+v", st)
	}
}
