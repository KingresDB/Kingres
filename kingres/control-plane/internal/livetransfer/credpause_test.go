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
