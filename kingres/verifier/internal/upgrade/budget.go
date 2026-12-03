// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// The budget of the copy phase (review P2). Only one request copies at a time, so a peer of the service's own uid could still starve an install by chaining
// copies that fail (a hash that does not match after 4 GiB were written, a deadline). Every copy that ends in a refusal is written down, and after a few
// of them the helper refuses to copy for a time that grows, and refuses when the bytes of failed copies in the last hour are too many. A copy that
// succeeds clears the count. The slot itself stays an unfair lock polled with a random pause: the budget, not the queue, limits what a peer can take.
type copyBudgetState struct {
	Fails       int   `json:"fails"`
	Last        int64 `json:"last"`
	Bytes       int64 `json:"bytes"`
	WindowStart int64 `json:"window_start"`
}

const (
	budgetFreeFails = 3                // copies that fail before the helper starts to refuse
	budgetMaxWait   = 10 * time.Minute // the longest refusal
	budgetHourBytes = 16 << 30         // bytes of failed copies that one hour allows
)

func (h *Helper) budgetPath() string { return filepath.Join(h.c.StateDir, "copy.budget") }

func (h *Helper) readBudget() copyBudgetState {
	var s copyBudgetState
	if b, err := os.ReadFile(h.budgetPath()); err == nil && len(b) < 1024 {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// copyBudget refuses a copy while the peer is over its budget. It is called inside the copy slot.
func (h *Helper) copyBudget() *Response {
	s := h.readBudget()
	now := h.c.Now().Unix()
	if now-s.WindowStart < 3600 && s.Bytes > budgetHourBytes {
		return refuse(CodeBusy, "too many bytes of copies that failed in the last hour: ask again later")
	}
	if s.Fails >= budgetFreeFails {
		wait := 10 * time.Second << uint(min(s.Fails-budgetFreeFails, 6))
		if wait > budgetMaxWait {
			wait = budgetMaxWait
		}
		if now-s.Last < int64(wait/time.Second) {
			return refuse(CodeBusy, "copies of files that did not verify came in a row: ask again after a pause")
		}
	}
	return nil
}

// copyOutcome writes down how a copy ended and how many bytes it wrote.
func (h *Helper) copyOutcome(ok bool, copied int64) {
	s := h.readBudget()
	now := h.c.Now().Unix()
	if now-s.WindowStart >= 3600 {
		s.WindowStart, s.Bytes = now, 0
	}
	if ok {
		s.Fails = 0
	} else {
		s.Fails++
		s.Last = now
		s.Bytes += copied
	}
	if b, err := json.Marshal(s); err == nil {
		_ = os.WriteFile(h.budgetPath(), b, 0o600)
	}
}

// countWriter counts the bytes that were written.
type countWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}
