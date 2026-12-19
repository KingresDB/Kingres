// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradestore

import (
	"errors"
	"strings"
	"testing"
)

// A write of unknown size (a package that streams in) may take up to the largest file, so the room that the reserve asks for is checked for that size, not for none.
func TestAWriteOfUnknownSizeNeedsTheRoomOfTheLargestFile(t *testing.T) {
	free := int64(MaxFile) + 400 - 1
	s := &Store{Root: t.TempDir(), Reserve: 400, Quota: 4 * MaxFile, Free: func(string) (int64, bool) { return free, true }}
	put := func(name string) error {
		_, err := s.Put("0.3.0", 18, name, strings.NewReader("x"), -1)
		return err
	}
	if err := put("a"); !errors.Is(err, ErrQuota) {
		t.Fatalf("one byte short of the largest file and the reserve: %v", err)
	}
	free++
	if err := put("b"); err != nil {
		t.Fatal(err)
	}
}
