// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

// A slow client of one upload does not hold up the others: the bytes of a chunk are read outside the lock of all the uploads.
func TestASlowChunkDoesNotBlockTheOtherUploads(t *testing.T) {
	u := &Uploads{Root: t.TempDir() + "/u", Listed: func(string) (bool, bool) { return true, true }}
	up, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS", SizeBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { _, err := u.Chunk(up.UploadID, 0, 10, pr); done <- err }()
	time.Sleep(100 * time.Millisecond) // the chunk is waiting for its bytes
	other := make(chan error, 1)
	go func() {
		if _, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS.note", SizeBytes: 10}); err != nil {
			other <- err
			return
		}
		_, err := u.Get(up.UploadID)
		other <- err
	}()
	select {
	case err := <-other:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("an upload that waits for a slow client blocked the others")
	}
	// the same upload accepts one chunk at a time: a second one waits for the first
	_, _ = pw.Write([]byte("0123456789"))
	_ = pw.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// The completed upload of a name does not block the upload of the same name for the next release, and the sums and the note of a release that was never finished go in time.
func TestACompletedUploadOfTheSameNameIsReplacedAndOldOnesGo(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	u := &Uploads{Root: t.TempDir() + "/u", Now: func() time.Time { return now }, Listed: func(string) (bool, bool) { return true, true }}
	first, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS", SizeBytes: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := u.Chunk(first.UploadID, 0, 10, strings.NewReader("0123456789")); err != nil {
		t.Fatal(err)
	}
	second, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS", SizeBytes: 12})
	if err != nil {
		t.Fatalf("the sums of the next release: %v", err)
	}
	if second.UploadID == first.UploadID {
		t.Error("the new upload took the id of the old one")
	}
	if _, err := u.Get(first.UploadID); err == nil {
		t.Error("the completed upload that was replaced is still there")
	}
	// an open upload of the name is a conflict as before
	if _, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS", SizeBytes: 12}); err == nil {
		t.Error("two open uploads of one name")
	}
	if _, err := u.Chunk(second.UploadID, 0, 12, strings.NewReader("abcdefghijkl")); err != nil {
		t.Fatal(err)
	}
	now = now.Add(15 * 24 * time.Hour)
	if n := u.Janitor(); n != 1 {
		t.Errorf("the janitor removed %d", n)
	}
	if _, err := u.Get(second.UploadID); err == nil {
		t.Error("the sums of a release that was never finished stay for ever")
	}
}

// A check of the releases does not turn an uploaded release into one that GitHub has: an air-gapped cluster could not fetch it again.
func TestCheckKeepsTheSourceOfAnUploadedRelease(t *testing.T) {
	ctx := context.Background()
	s, _, _, repo, _ := jobService(t)
	_ = repo.PutRelease(ctx, ReleaseRec{Version: "0.3.0", Source: "upload", Stored: true, Verified: true, SignedBy: "ab"})
	if _, err := s.Check(ctx); err != nil {
		t.Fatal(err)
	}
	recs, _ := repo.Releases(ctx)
	if len(recs) != 1 || recs[0].Source != "upload" || !recs[0].Stored || recs[0].SignedBy != "ab" {
		t.Errorf("%+v", recs)
	}
}
