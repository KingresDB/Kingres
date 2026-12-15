// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

func cdcUpdate(t *testing.T, o *Ops, body string) error {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	_, err := o.UpdateClusterSettings(context.Background(), "alice", api.ClusterSettingsUpdateRequest{Cdc: m})
	return err
}

// A value outside its range, a name that is not a setting, a group that is not an object and an empty document are refused with the path of the field, before anything is stored.
func TestCdcSettingsAreValidated(t *testing.T) {
	for name, body := range map[string]string{
		"out of range":      `{"maxMirrors": 99}`,
		"nested range":      `{"snapshot": {"chunkRows": 5}}`,
		"unknown name":      `{"bogus": 1}`,
		"unknown group":     `{"cutover": {"bogus": 1}}`,
		"group is a number": `{"drift": 5}`,
		"wrong enum":        `{"drift": {"mode": "full"}}`,
		"empty":             `{}`,
	} {
		err := cdcUpdate(t, &Ops{}, body)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Status != 400 && p.Status != 422 || len(p.Errors) == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	err := cdcUpdate(t, &Ops{}, `{"snapshot": {"chunkRows": 5}}`)
	var p *problem.Problem
	if errors.As(err, &p) && len(p.Errors) > 0 && p.Errors[0].Field != "/cdc/snapshot/chunkRows" {
		t.Errorf("the path of the field: %q", p.Errors[0].Field)
	}
	// a valid update reaches the store, which this test has none of
	if p := problemOf(t, cdcUpdate(t, &Ops{}, `{"maxMirrors": 8, "snapshot": {"chunkRows": 5000}}`)); p.Code != problem.UnsupportedOp {
		t.Errorf("a valid update must reach the store: %+v", p)
	}
}

// The switch cannot go on while a server lacks a sealed store, and the answer names the servers. A server without the package of change data capture no longer stops the
// switch (main-session decision of 2026-12-12: only the Debezium source kinds need the package, and they are checked when a mirror is created or started).
func TestCdcSwitchOnNeedsEveryServer(t *testing.T) {
	o := &Ops{CdcCapability: func(context.Context) ([]string, []string, error) { return []string{"s2"}, nil, nil }}
	if p := problemOf(t, cdcUpdate(t, o, `{"enabled": true}`)); p.Code != problem.UnsupportedOp {
		t.Errorf("a server without the package must not stop the switch: %+v", p)
	}
	o = &Ops{CdcCapability: func(context.Context) ([]string, []string, error) { return nil, []string{"s3"}, nil }}
	if p := problemOf(t, cdcUpdate(t, o, `{"enabled": true}`)); p.Code != problem.CredentialSealUnavailable {
		t.Errorf("a server without a sealed store: %+v", p)
	}
	o = &Ops{CdcCapability: func(context.Context) ([]string, []string, error) { return nil, nil, nil }}
	if p := problemOf(t, cdcUpdate(t, o, `{"enabled": true}`)); p.Code != problem.UnsupportedOp {
		t.Errorf("every server able must reach the store: %+v", p)
	}
	// the switch off asks nothing of the servers
	o = &Ops{CdcCapability: func(context.Context) ([]string, []string, error) { t.Error("asked"); return nil, nil, nil }}
	_ = cdcUpdate(t, o, `{"enabled": false}`)
}
