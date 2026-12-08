// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type fakeGate struct {
	sealed bool
	active int
	err    error
	asked  []string
}

func (f *fakeGate) ReadableEverywhere(context.Context) (bool, error) {
	f.asked = append(f.asked, "sealed")
	return f.sealed, f.err
}

func (f *fakeGate) ActiveTransfers(context.Context) (int, error) {
	f.asked = append(f.asked, "active")
	return f.active, f.err
}

func codeOf(err error) problem.Code {
	var p *problem.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func TestCheckSwitchOn(t *testing.T) {
	ctx := context.Background()
	if err := CheckSwitch(ctx, &fakeGate{sealed: true}, true); err != nil {
		t.Errorf("sealed everywhere: %v", err)
	}
	if c := codeOf(CheckSwitch(ctx, &fakeGate{sealed: false}, true)); c != problem.CredentialSealUnavailable {
		t.Errorf("a server whose key cannot be opened: %q", c)
	}
	// Switching on does not look at the transfers, and a read that failed is no permission.
	g := &fakeGate{sealed: true}
	_ = CheckSwitch(ctx, g, true)
	if len(g.asked) != 1 || g.asked[0] != "sealed" {
		t.Errorf("asked %v", g.asked)
	}
	boom := errors.New("cannot read")
	if err := CheckSwitch(ctx, &fakeGate{sealed: true, err: boom}, true); !errors.Is(err, boom) {
		t.Errorf("a failed read must refuse the change: %v", err)
	}
}

func TestCheckSwitchOff(t *testing.T) {
	ctx := context.Background()
	if err := CheckSwitch(ctx, &fakeGate{}, false); err != nil {
		t.Errorf("nothing active: %v", err)
	}
	if c := codeOf(CheckSwitch(ctx, &fakeGate{active: 1}, false)); c != problem.TransferInProgress {
		t.Errorf("one active transfer: %q", c)
	}
	boom := errors.New("cannot read")
	if err := CheckSwitch(ctx, &fakeGate{err: boom}, false); !errors.Is(err, boom) {
		t.Errorf("a failed read must refuse the change: %v", err)
	}
}

func TestRecordsGateWithoutAStoreNeverSeals(t *testing.T) {
	ok, err := RecordsGate{}.ReadableEverywhere(context.Background())
	if ok || err != nil {
		t.Errorf("no credential store: %v %v", ok, err)
	}
	g := RecordsGate{Readable: func(context.Context) (bool, error) { return true, nil }}
	if ok, _ := g.ReadableEverywhere(context.Background()); !ok {
		t.Error("the store's answer is passed on")
	}
}
