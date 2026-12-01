// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package worm

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/anchor"
)

func readbackFixture(t *testing.T) (*fakeS3, *Target, anchor.WORMEvidence, anchor.Payload) {
	t.Helper()
	f := newFakeS3()
	t.Cleanup(f.close)
	tg := newTarget(t, f)
	p := testPayload(t, "5", 1)
	_, ev := mustSubmit(t, tg, p)
	return f, tg, ev, p
}

func TestReadBackReturnsWhatTheStoreHoldsWhenItIsWhatTheEvidenceSays(t *testing.T) {
	_, tg, ev, p := readbackFixture(t)
	rb, err := tg.ReadBack(context.Background(), ev)
	if err != nil {
		t.Fatal(err)
	}
	if string(rb.Note) != string(p.SignedNote) || rb.LockMode != ev.LockMode || rb.RetainUntil.IsZero() || rb.LastModified.IsZero() {
		t.Errorf("%+v", rb)
	}
	if err := ev.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A difference of the object, of its lock or of its length is an error of this package ("worm: ..."); a store that is gone or refuses is an *anchor.Error.
func TestReadBackSaysWhatDiffers(t *testing.T) {
	for name, tc := range map[string]struct {
		mutate func(f *fakeS3, v *fakeVersion)
		want   string
	}{
		"bytes":  {func(_ *fakeS3, v *fakeVersion) { v.body = append([]byte("X"), v.body[1:]...) }, "bytes of the version"},
		"length": {func(_ *fakeS3, v *fakeVersion) { v.body = append(v.body, '!') }, "length differs"},
		"mode":   {func(_ *fakeS3, v *fakeVersion) { v.mode = "GOVERNANCE" }, "lock mode differs"},
		"retain": {func(_ *fakeS3, v *fakeVersion) { v.retain = anchor.FormatTime(time.Now().Add(1000 * time.Hour)) }, "retention date differs"},
	} {
		t.Run(name, func(t *testing.T) {
			f, tg, ev, _ := readbackFixture(t)
			f.mu.Lock()
			tc.mutate(f, f.objects[ev.Key][0])
			f.mu.Unlock()
			_, err := tg.ReadBack(context.Background(), ev)
			var ae *anchor.Error
			if err == nil || errors.As(err, &ae) || !strings.HasPrefix(err.Error(), "worm:") || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%v", err)
			}
		})
	}
}

// A missing version answers with the code of the store (a HEAD has no body, so the GET is asked), a refusal and an outage are not a difference.
func TestReadBackMapsTheAnswersOfTheStore(t *testing.T) {
	f, tg, ev, _ := readbackFixture(t)
	f.mu.Lock()
	delete(f.objects, ev.Key)
	f.mu.Unlock()
	_, err := tg.ReadBack(context.Background(), ev)
	var ae *anchor.Error
	if !errors.As(err, &ae) || ae.Status != 404 || ae.Code != "s3_nosuchkey" {
		t.Fatalf("a missing object: %v", err)
	}
	f2, tg2, ev2, _ := readbackFixture(t)
	f2.mu.Lock()
	f2.headStatus = 503
	f2.mu.Unlock()
	if _, err := tg2.ReadBack(context.Background(), ev2); !errors.As(err, &ae) || !anchor.IsRetryable(err) {
		t.Errorf("a store that answers 503 is not a difference: %v", err)
	}
	f3, tg3, ev3, _ := readbackFixture(t)
	f3.mu.Lock()
	f3.getStatus = 500
	f3.mu.Unlock()
	if _, err := tg3.ReadBack(context.Background(), ev3); !errors.As(err, &ae) {
		t.Errorf("a failing GET: %v", err)
	}
	if _, err := tg3.ReadBack(context.Background(), anchor.WORMEvidence{}); err == nil {
		t.Error("evidence that is not valid was accepted")
	}
}

func TestReadBackHonoursItsContext(t *testing.T) {
	_, tg, ev, _ := readbackFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tg.ReadBack(ctx, ev); err == nil {
		t.Error("a cancelled read-back succeeded")
	}
}
