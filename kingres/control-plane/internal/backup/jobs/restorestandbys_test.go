// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package jobs

import (
	"fmt"
	"strings"
	"testing"
)

func TestEveryStandbyIsReleasedBeforeTheFirstIsRebuilt(t *testing.T) {
	var calls []string
	err := releaseThenRebuild([]int{0, 1, 2}, func(i int) error { calls = append(calls, fmt.Sprint("release", i)); return nil },
		func(g int) error { calls = append(calls, fmt.Sprint("rebuild", g)); return nil })
	if got := strings.Join(calls, " "); err != nil || got != "release0 release1 release2 rebuild0 rebuild1 rebuild2" {
		t.Fatal(got, err)
	}
}
