// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/relay"
)

// UpgradeFrame is the frame that starts the body of POST /upgrade/receive (phase 19): which file of which release, how long it is and the SHA-256 that the signed sums give it. The raw bytes
// of the file follow the frame. Nothing here is a path: the version, the major and the plain name are checked by the store that writes the file.
type UpgradeFrame struct {
	Version string `json:"version"`
	Major   int    `json:"major"`
	Name    string `json:"name"`
	Size    int64  `json:"size"`
	// SHA256 is the lower case hex of the hash the file must have.
	SHA256 string `json:"sha256"`
	// Replace says that a file of this name with another hash is to be replaced by this one (the leader sends it after the helper found the stored file damaged); without it a
	// file with another hash is a conflict.
	Replace bool `json:"replace,omitempty"`
}

// UpgradeIdle is how long a transfer of a release file may stand still before it is ended (the reads move the deadline of the connection, as for the streaming relay).
const UpgradeIdle = 60 * time.Second

// upgradeReceive serves POST /upgrade/receive. The body is a frame and then the bytes of the file. It has no size limit of the server's body limit (the receiver enforces the size of
// the frame, at most the quota of its store), and the connection's deadlines move with every read.
func (s *Server) upgradeReceive(w http.ResponseWriter, r *http.Request, peer string) {
	var f UpgradeFrame
	if err := relay.ReadFrame(r.Body, &f); err != nil {
		if errors.Is(err, relay.ErrFrameTooLarge) {
			fail(w, http.StatusRequestEntityTooLarge, "frame_too_large", "The frame is larger than 64 KiB.")
			return
		}
		fail(w, http.StatusBadRequest, "bad_request", "The body does not start with a valid frame.")
		return
	}
	if s.be.UpgradeReceive == nil {
		fail(w, http.StatusNotImplemented, "not_available", "This server cannot receive release files.")
		return
	}
	body := relay.NewIdleBody(r.Body, http.NewResponseController(w), UpgradeIdle)
	res, err := s.be.UpgradeReceive(r.Context(), peer, f, io.LimitReader(body, f.Size+1))
	if err != nil {
		s.answerError(w, "POST /upgrade/receive", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
