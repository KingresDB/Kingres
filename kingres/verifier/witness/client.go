// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package witness

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/KingresDB/Kingres/kingres/verifier/internal/merkle"
)

// Doer is the part of an HTTP client the witness client needs. kingresd passes a client whose dialer only reaches the hosts the
// settings name.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client talks to one witness.
type Client struct {
	// Submission and Monitoring are the URL prefixes of tlog-witness (no trailing slash); an empty Monitoring means the submission
	// prefix.
	Submission, Monitoring string
	HTTP                   Doer
	// OnSize, when set, is called with the size a witness reports in a 409 answer.
	OnSize func(size uint64)
}

// Refused is the error of an answer other than 200: the witness looked at the request and said no.
type Refused struct {
	Status int
	Text   string
	// Size is the size in the body of a 409.
	Size uint64
}

func (r *Refused) Error() string {
	return fmt.Sprintf("the witness answered %d: %s", r.Status, r.Text)
}

// IsFork reports whether the answer says the checkpoint does not extend the one the witness holds (422 on a request that was
// otherwise valid) or is smaller (400): the log is not the one the witness saw.
func (r *Refused) IsFork() bool {
	return r.Status == http.StatusUnprocessableEntity || r.Status == http.StatusBadRequest
}

func (c *Client) post(ctx context.Context, url string, body []byte) (int, string, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	return c.do(req)
}

func (c *Client) do(req *http.Request) (int, string, []byte, error) {
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswerSize+1))
	if err != nil {
		return 0, "", nil, err
	}
	if len(b) > MaxAnswerSize {
		return 0, "", nil, errors.New("the answer of the witness is too large")
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), b, nil
}

// ProofFunc returns the consistency proof from size old to size new of the log being submitted.
type ProofFunc func(old, size uint64) ([]merkle.Hash, error)

// AddCheckpoint submits a checkpoint note with the old size the caller believes the witness holds (0 when it does not know) and
// returns the cosignatures. On a 409 it learns the size of the witness and asks proof for the proof from that size, once (a second
// 409 is an error: the witness changed under us, and the next round tries again). It never retries a refusal.
func (c *Client) AddCheckpoint(ctx context.Context, note []byte, old uint64, proof ProofFunc) ([]Cosignature, error) {
	for attempt := 0; attempt < 2; attempt++ {
		var p []merkle.Hash
		if old > 0 {
			var err error
			// a request whose old size is the size of the note needs an empty proof, which proof returns for equal sizes
			if p, err = proof(old, noteSize(note)); err != nil {
				return nil, fmt.Errorf("the consistency proof from %d: %w", old, err)
			}
		}
		body, err := EncodeAddRequest(old, p, note)
		if err != nil {
			return nil, err
		}
		status, ctype, ans, err := c.post(ctx, c.Submission+PathAddCheckpoint, body)
		if err != nil {
			return nil, err
		}
		switch status {
		case http.StatusOK:
			return ParseLines(ans)
		case http.StatusConflict:
			if !strings.HasPrefix(ctype, ContentTypeSize) {
				return nil, &Refused{Status: status, Text: clip(ans)}
			}
			size, err := ParseSize(ans)
			if err != nil {
				return nil, fmt.Errorf("the size in the 409 answer: %w", err)
			}
			if c.OnSize != nil {
				c.OnSize(size)
			}
			if attempt == 1 || size == old {
				return nil, &Refused{Status: status, Text: fmt.Sprintf("the witness holds size %d", size), Size: size}
			}
			old = size
		default:
			return nil, &Refused{Status: status, Text: clip(ans)}
		}
	}
	return nil, errors.New("unreachable")
}

// CloseLog sends a closing statement.
func (c *Client) CloseLog(ctx context.Context, statement []byte) error {
	status, _, ans, err := c.post(ctx, c.Submission+PathCloseLog, statement)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return &Refused{Status: status, Text: clip(ans)}
	}
	return nil
}

// CheckCloseLog is the dry run of CloseLog: it records nothing at the witness. It returns recorded true when the witness has the statement
// recorded already, false when it would record it; a statement it would refuse is a *Refused error.
func (c *Client) CheckCloseLog(ctx context.Context, statement []byte) (recorded bool, err error) {
	status, _, ans, err := c.post(ctx, c.Submission+PathCloseLogCheck, statement)
	if err != nil {
		return false, err
	}
	if status != http.StatusOK {
		return false, &Refused{Status: status, Text: clip(ans)}
	}
	switch strings.TrimSpace(string(ans)) {
	case CheckAlreadyRecorded:
		return true, nil
	case CheckWouldRecord:
		return false, nil
	}
	return false, &Refused{Status: status, Text: "an answer that is not one of the dry run: " + clip(ans)}
}

// Latest fetches the latest checkpoint the witness holds for an origin (the monitoring call). A 404 is ErrNeverCosigned.
func (c *Client) Latest(ctx context.Context, origin string) ([]byte, error) {
	base := c.Monitoring
	if base == "" {
		base = c.Submission
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+MonitorPath(origin), nil)
	if err != nil {
		return nil, err
	}
	status, _, ans, err := c.do(req)
	if err != nil {
		return nil, err
	}
	switch status {
	case http.StatusOK:
		return ans, nil
	case http.StatusNotFound:
		return nil, ErrNeverCosigned
	}
	return nil, &Refused{Status: status, Text: clip(ans)}
}

// ErrNeverCosigned: the witness has not cosigned a checkpoint of the log.
var ErrNeverCosigned = errors.New("the witness has never cosigned a checkpoint of this log")

func clip(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 {
			return ' '
		}
		return r
	}, s)
}

// noteSize reads the size of the checkpoint of a note the caller built (its third line); it is 0 for a note that does not parse, and
// the witness then refuses the request.
func noteSize(note []byte) uint64 {
	lines := strings.SplitN(string(note), "\n", 4)
	if len(lines) < 3 {
		return 0
	}
	n, err := canonicalUint(lines[1], 1<<62)
	if err != nil {
		return 0
	}
	return n
}
