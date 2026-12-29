// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRestoreShowListsWhatWasNotRestoredInFull(t *testing.T) {
	long := "public.t: index t_i was not made: it uses public.f, which alice owns. " + strings.Repeat("x", 120) + " END"
	obj := map[string]any{"id": 4, "report": map[string]any{"report": map[string]any{"notRestored": []any{"owners and grants", long}}}}
	var b bytes.Buffer
	renderRestore(&b, obj)
	if out := b.String(); !strings.Contains(out, "\nnot restored\n  owners and grants\n  "+long+"\n") {
		t.Fatal(out)
	}
}
