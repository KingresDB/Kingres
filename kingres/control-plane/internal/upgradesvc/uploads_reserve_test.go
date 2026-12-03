// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradesvc

import "testing"

// An upload that would leave the volume with less than the reserve is refused when it is created.
func TestAnUploadIsRefusedBelowTheReserve(t *testing.T) {
	u := &Uploads{Root: t.TempDir() + "/u", Reserve: 1000, Free: func(string) (int64, bool) { return 1500, true }, Listed: func(string) (bool, bool) { return true, true }}
	if _, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS", SizeBytes: 400}); err != nil {
		t.Fatalf("400 of 1500 leaves 1100: %v", err)
	}
	if _, err := u.Create(CreateUploadRequest{FileName: "kingres-SHA256SUMS.note", SizeBytes: 600}); err == nil {
		t.Error("600 of 1500 leaves 900, below the reserve")
	}
}
