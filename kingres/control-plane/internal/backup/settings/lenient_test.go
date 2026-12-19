// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package settings

import "testing"

// A stored document that Parse refuses can be repaired by a patch: the readable values stay, the patch is laid over them and the result is validated.
func TestAStoredDocumentThatDoesNotValidateCanBeRepairedByAPatch(t *testing.T) {
	stored := []byte(`{"nosuchsetting":1,"archive":{"pushParallelism":99}}`)
	if _, err := Parse(stored); err == nil {
		t.Fatal("the test needs a document that Parse refuses")
	}
	base := ParseLenient(stored)
	if _, err := Merge(base, []byte(`{}`)); err == nil {
		t.Error("a patch that repairs nothing was accepted")
	}
	got, err := Merge(base, []byte(`{"archive":{"pushParallelism":2}}`))
	if err != nil {
		t.Fatalf("the repairing patch was refused: %v", err)
	}
	if got.Archive.PushParallelism != 2 {
		t.Errorf("pushParallelism = %d", got.Archive.PushParallelism)
	}
}
