// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

//go:build !linux

package helperclient

import (
	"context"
	"os"
)

func (c *Client) exchange(context.Context, []byte, []*os.File) ([]byte, error) {
	return nil, ErrUnsupported
}
