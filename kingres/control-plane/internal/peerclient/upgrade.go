// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package peerclient

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/relay"
)

// longCalls are the calls that take as long as the helper of the server takes (a copy of a package of up to a gigabyte, a verify, an install that restarts the service), which is
// more than the time limit of the ordinary client. They use the client without a limit of its own: the context of the caller ends them.
var longCalls = map[string]bool{"/upgrade/verify": true, "/upgrade/install": true}

func isLong(path string) bool {
	p, _, _ := strings.Cut(path, "?")
	return longCalls[p]
}

// UpgradeReceive sends one release file to a server: one POST /upgrade/receive whose body is the frame f and then the raw bytes of body, and whose answer is JSON, decoded into out.
// Nothing is repeated here: the body was read, and the caller (a step of the fetch) asks again as a whole, which the receiver answers as skipped when the file is stored.
func (c *Client) UpgradeReceive(ctx context.Context, serverID string, f internalapi.UpgradeFrame, body io.Reader, out any) error {
	if c.cfg.Fault.OutboundBlocked(serverID) {
		return fmt.Errorf("%w: %w: %s: blocked by the fault hook", ErrUnreachable, errBlocked, serverID)
	}
	p, ok := c.cfg.Peers.Get(serverID)
	if !ok {
		return fmt.Errorf("%w: %s", ErrUnknownPeer, serverID)
	}
	hc, err := c.streamClient(serverID)
	if err != nil {
		return err
	}
	target, err := internalapi.URL(p.InternalAddr, "/upgrade/receive")
	if err != nil {
		return err
	}
	frame, err := relay.EncodeFrame(f)
	if err != nil {
		return err
	}
	var rd io.Reader = strings.NewReader(string(frame))
	if body != nil {
		rd = io.MultiReader(rd, body)
	}
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, target, rd)
	if err != nil {
		return err
	}
	hr.Header.Set(internalapi.HeaderVersion, internalapi.Version)
	hr.Header.Set("Content-Type", "application/octet-stream")
	resp, err := hc.Do(hr)
	if err != nil {
		var unknown x509.UnknownAuthorityError
		if errors.As(err, &unknown) {
			return fmt.Errorf("%w: %s", ErrNotMember, serverID)
		}
		return fmt.Errorf("%w: %s: %w", ErrUnreachable, serverID, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrUnreachable, serverID, err)
	}
	if resp.StatusCode/100 != 2 {
		var pe struct{ Error, Message string }
		_ = json.Unmarshal(data, &pe)
		return &APIError{Status: resp.StatusCode, Code: peerText(pe.Error, 64), Message: peerText(pe.Message, MaxPeerText)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("peerclient: the answer of %s is not valid: %w", serverID, err)
		}
	}
	return nil
}
