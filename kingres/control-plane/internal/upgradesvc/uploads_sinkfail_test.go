// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"errors"
	"strings"
	"testing"
)

// A sink that fails for a reason that is not a verdict on the file does not leave the upload full: the client starts again at offset 0.
func TestASinkFailureLeavesTheUploadRetryable(t *testing.T) {
	fail := true
	u := &Uploads{Root: t.TempDir() + "/u", Listed: func(string) (bool, bool) { return true, true }}
	u.Sink = func(UploadFile) error {
		if fail {
			return errors.New("disk full")
		}
		return nil
	}
	up, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS", SizeBytes: 5})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Chunk(up.UploadID, 0, 5, strings.NewReader("hello")); err == nil {
		t.Fatal("the sink failed, the chunk must fail")
	}
	fail = false
	if _, err := u.Chunk(up.UploadID, 0, 5, strings.NewReader("hello")); err != nil {
		t.Fatalf("the retry from offset 0 must work: %v", err)
	}
	got, err := u.Get(up.UploadID)
	if err != nil || got.Offset != 5 {
		t.Fatalf("offset=%d err=%v", got.Offset, err)
	}
}
