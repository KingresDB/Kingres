// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgradepeer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/helperclient"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/peerclient"
)

// Caller is the transport of the leader: peerclient.Client.
type Caller interface {
	Do(ctx context.Context, serverID, method, path string, in, out any) error
	UpgradeReceive(ctx context.Context, serverID string, f internalapi.UpgradeFrame, body io.Reader, out any) error
}

// Client makes the upgrade calls from the leader to a server.
type Client struct{ Peer Caller }

// translate reads a refusal back: a code of the helper (E_HASH, E_BUSY, ...) is the helper's refusal again, so that the run treats it as it treats the helper's own answer; any
// other answer or transport failure is returned as it is.
func translate(server string, err error) error {
	var ae *peerclient.APIError
	if errors.As(err, &ae) && strings.HasPrefix(ae.Code, "E_") {
		return &helperclient.Error{Server: server, Code: ae.Code, Message: ae.Message}
	}
	return err
}

// Receive sends one file of a release to a server and has it stored.
func (c Client) Receive(ctx context.Context, server string, f internalapi.UpgradeFrame, body io.Reader) (ReceiveResult, error) {
	var out ReceiveResult
	if err := c.Peer.UpgradeReceive(ctx, server, f, body, &out); err != nil {
		return ReceiveResult{}, translate(server, err)
	}
	return out, nil
}

// Verify has the helper of the server verify the set.
func (c Client) Verify(ctx context.Context, server string, r SetRequest) (HelperAnswer, error) {
	var out HelperAnswer
	if err := c.Peer.Do(ctx, server, http.MethodPost, "/upgrade/verify", r, &out); err != nil {
		return HelperAnswer{}, translate(server, err)
	}
	return out, nil
}

// Install has the helper of the server install the set under the request key. The helper restarts the service of the server inside the install, so a transport failure of this
// call is not a failure of the install: the caller asks Status with the same key.
func (c Client) Install(ctx context.Context, server string, r SetRequest) (HelperAnswer, error) {
	var out HelperAnswer
	if err := c.Peer.Do(ctx, server, http.MethodPost, "/upgrade/install", r, &out); err != nil {
		return HelperAnswer{}, translate(server, err)
	}
	return out, nil
}

// Status reads the state of the server. ref and key are optional: the files of a release in the store of the server, and the state of an install request key.
func (c Client) Status(ctx context.Context, server string, ref *ReleaseRef, key string) (StatusResult, error) {
	var q []string
	if key != "" {
		q = append(q, "key="+key)
	}
	if ref != nil {
		q = append(q, "version="+ref.Version, fmt.Sprintf("major=%d", ref.Major))
	}
	path := "/upgrade/status"
	if len(q) > 0 {
		path += "?" + strings.Join(q, "&")
	}
	var out StatusResult
	if err := c.Peer.Do(ctx, server, http.MethodGet, path, nil, &out); err != nil {
		return StatusResult{}, translate(server, err)
	}
	return out, nil
}

// Clean has the server remove every release of its store but the ones named.
func (c Client) Clean(ctx context.Context, server string, keep []ReleaseRef) (CleanResult, error) {
	var out CleanResult
	if err := c.Peer.Do(ctx, server, http.MethodPost, "/upgrade/clean", CleanRequest{Keep: keep}, &out); err != nil {
		return CleanResult{}, translate(server, err)
	}
	return out, nil
}

// AddKey gives the helper of the server a release key with its endorsement (nil: pending).
func (c Client) AddKey(ctx context.Context, server, key string, endorsement []byte) (HelperAnswer, error) {
	var out HelperAnswer
	if err := c.Peer.Do(ctx, server, http.MethodPost, "/upgrade/keys", KeysRequest{Op: "add", Key: key, Endorsement: endorsement}, &out); err != nil {
		return HelperAnswer{}, translate(server, err)
	}
	return out, nil
}

// RetireKey gives the helper of the server a retirement statement.
func (c Client) RetireKey(ctx context.Context, server, fingerprint string, statement []byte) (HelperAnswer, error) {
	var out HelperAnswer
	if err := c.Peer.Do(ctx, server, http.MethodPost, "/upgrade/keys", KeysRequest{Op: "retire", Fingerprint: fingerprint, Statement: statement}, &out); err != nil {
		return HelperAnswer{}, translate(server, err)
	}
	return out, nil
}
