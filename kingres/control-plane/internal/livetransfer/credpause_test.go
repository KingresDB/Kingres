// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type failFactory struct{ err error }

func (f failFactory) Open(context.Context, int64) (*OutRun, error) { return nil, f.err }

// A step whose factory cannot open the secrets tells the owner why, once, and still fails with the error; an error that is not about a secret tells nobody.
func TestADriverStepThatCannotUseASecretTellsWhy(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{ClassifyCredential(ErrRoleSecretMissing), "credential_missing"},
		{fmt.Errorf("%w: %w", ErrCredentialBinding, errors.New("x")), "binding_mismatch"},
		{errors.New("the target refused"), ""},
	} {
		var got []string
		d := &RunDriver{Factory: failFactory{tc.err}, OnCredential: func(_ context.Context, id int64, detail string) { got = append(got, fmt.Sprint(id, detail)) }}
		err := d.Do(context.Background(), StepPrepareRoles, TaskInput{TransferID: 7})
		if err == nil || !errors.Is(err, tc.err) {
			t.Errorf("%v: the step did not fail with the error: %v", tc.err, err)
		}
		if tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0] != "7"+tc.want) {
			t.Errorf("%v: told %v, want %q", tc.err, got, tc.want)
		}
	}
}

type memPauses struct {
	paused map[int64]bool
	resume []int64
}

func (m *memPauses) Pause(context.Context, int64, string) (bool, error) { return true, nil }
func (m *memPauses) Paused(context.Context) ([]int64, error) {
	var out []int64
	for id := int64(1); id < 10; id++ {
		if m.paused[id] {
			out = append(out, id)
		}
	}
	return out, nil
}
func (m *memPauses) Resume(_ context.Context, id int64) (bool, error) {
	m.resume = append(m.resume, id)
	delete(m.paused, id)
	return true, nil
}

// The pass takes back the transfers whose secrets open again and leaves the others paused.
func TestResumeOpenedTakesBackOnlyWhatOpens(t *testing.T) {
	p := &memPauses{paused: map[int64]bool{2: true, 3: true, 5: true}}
	open := func(_ context.Context, id int64) error {
		if id == 3 {
			return errors.New("the key is still gone")
		}
		return nil
	}
	got, err := ResumeOpened(context.Background(), p, open)
	if err != nil || len(got) != 2 || got[0] != 2 || got[1] != 5 || !p.paused[3] {
		t.Errorf("%v %v %v", got, err, p.paused)
	}
}

type memRedrives struct {
	pending []int64
	driven  []int64
}

func (m *memRedrives) Pending(context.Context) ([]int64, error) { return m.pending, nil }
func (m *memRedrives) Driven(_ context.Context, id int64) error {
	m.driven = append(m.driven, id)
	return nil
}

// The prepare task is submitted again once for each marked transfer; a transfer whose task still runs keeps its mark, and one failing submit does not stop the others.
func TestRedrivePrepareSubmitsOnceAndKeepsTheMarkOfABusyTransfer(t *testing.T) {
	m := &memRedrives{pending: []int64{2, 3, 4, 5}}
	var submitted []int64
	boom := errors.New("the store is down")
	got, err := RedrivePrepare(context.Background(), m, func(_ context.Context, id int64) error {
		submitted = append(submitted, id)
		switch id {
		case 3:
			return fmt.Errorf("%w", ErrBusy)
		case 4:
			return boom
		}
		return nil
	})
	if !errors.Is(err, boom) {
		t.Errorf("the error is %v, want the failing submit", err)
	}
	if len(submitted) != 4 || len(got) != 2 || got[0] != 2 || got[1] != 5 {
		t.Errorf("submitted %v, redriven %v", submitted, got)
	}
	if len(m.driven) != 2 || m.driven[0] != 2 || m.driven[1] != 5 {
		t.Errorf("marks removed for %v, want 2 and 5 only", m.driven)
	}
}

// A busy answer alone is no error: the next pass asks again.
func TestRedrivePrepareBusyIsNotAnError(t *testing.T) {
	m := &memRedrives{pending: []int64{9}}
	got, err := RedrivePrepare(context.Background(), m, func(context.Context, int64) error { return ErrBusy })
	if err != nil || len(got) != 0 || len(m.driven) != 0 {
		t.Errorf("%v %v %v", got, err, m.driven)
	}
}

// A transfer whose secrets do not open is reported to the caller with the reason, and the others are still taken back.
func TestResumeOpenedTellsWhyATransferStaysPaused(t *testing.T) {
	p := &memPauses{paused: map[int64]bool{2: true, 3: true}}
	var told []string
	got, err := ResumeOpened(context.Background(), p, func(_ context.Context, id int64) error {
		if id == 3 {
			return errors.New("the key is still gone")
		}
		return nil
	}, func(id int64, err error) { told = append(told, fmt.Sprint(id, ":", err)) })
	if err != nil || len(got) != 1 || got[0] != 2 || len(told) != 1 || told[0] != "3:the key is still gone" {
		t.Errorf("%v %v %v", got, err, told)
	}
}
