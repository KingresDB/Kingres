// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package restoreinst

import (
	"context"
	"time"
)

// WaitPausedForTest is the wait of StartPaused for the pause at the target.
func (r *Restorer) WaitPausedForTest(ctx context.Context, id int, want string, timeout time.Duration) (string, error) {
	return r.waitPaused(ctx, id, want, timeout)
}
