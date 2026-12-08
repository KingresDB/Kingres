// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package native

import "context"

// HoldScratchPlace takes a place of the scratch gate for a test that needs the gate to be full; the function it returns gives the place back.
func HoldScratchPlace(ctx context.Context, max int) (func(), error) { return acquireScratch(ctx, max) }
