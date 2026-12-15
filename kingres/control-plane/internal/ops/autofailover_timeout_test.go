// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The contract says that the time before an automatic failover is 30 to 3600 seconds ("the minimum is 30 since 0.10.0: a shorter time cannot tell a failure from a
// pause"); the update refused only a time under 1 second.
func TestAutoFailoverTimeoutIsAtLeastThirtySeconds(t *testing.T) {
	for _, n := range []int{-5, 0, 1, 29, 3601} {
		var req api.ClusterSettingsUpdateRequest
		body, _ := json.Marshal(map[string]any{"autoFailover": map[string]any{"timeoutSeconds": n}})
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatal(err)
		}
		_, err := (&Ops{}).UpdateClusterSettings(context.Background(), "admin", req)
		var p *problem.Problem
		if !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 1 || p.Errors[0].Field != "/autoFailover/timeoutSeconds" {
			t.Errorf("timeoutSeconds %d: %v", n, err)
		}
	}
}
