// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package settings

import "testing"

// A stored document that Parse refuses only because a value is out of its range is read whole by ParseUnvalidated, and a patch laid over it is validated.
func TestAStoredDocumentWithAValueOutOfRangeCanBeRepairedByAPatch(t *testing.T) {
	stored := []byte(`{"archive":{"pushParallelism":99},"summaries":{"keepDays":30}}`)
	if _, err := Parse(stored); err == nil {
		t.Fatal("the test needs a document that Parse refuses")
	}
	base, err := ParseUnvalidated(stored)
	if err != nil {
		t.Fatalf("a document with a value out of range must be readable: %v", err)
	}
	if base.Archive.PushParallelism != 99 || base.Summaries.KeepDays != 30 {
		t.Fatalf("a value of the document was not read: %+v", base)
	}
	if _, err := Merge(base, []byte(`{}`)); err == nil {
		t.Error("a patch that repairs nothing was accepted")
	}
	got, err := Merge(base, []byte(`{"archive":{"pushParallelism":2}}`))
	if err != nil {
		t.Fatalf("the repairing patch was refused: %v", err)
	}
	if got.Archive.PushParallelism != 2 || got.Summaries.KeepDays != 30 {
		t.Errorf("after the repair: %+v", got)
	}
}

// A stored document with a name this version does not know, or a value of the wrong type, is not read: reading it would drop that value, and a write after the
// patch would replace it by the default without anyone choosing that.
func TestAStoredDocumentWithAnUnknownNameOrAWrongTypeIsNotReadForARepair(t *testing.T) {
	for _, stored := range []string{
		`{"nosuchsetting":1,"archive":{"pushParallelism":2}}`,
		`{"summaries":{"keepDays":"30"}}`,
		`{"archive":{"pushParallelism":2}} {}`,
		`{"archive":`,
	} {
		if _, err := ParseUnvalidated([]byte(stored)); err == nil {
			t.Errorf("%s was read", stored)
		}
	}
	if got, err := ParseUnvalidated(nil); err != nil || got != Defaults() {
		t.Errorf("an empty document: %+v %v", got, err)
	}
}
