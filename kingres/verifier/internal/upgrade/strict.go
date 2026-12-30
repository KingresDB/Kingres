// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package upgrade

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// requestFields are the exact names of the fields of a request. Go's decoder matches names without regard to case, which a strict reader must not:
// the names are compared here, byte for byte, before the decoder fills the struct.
var requestFields = map[string]bool{
	"op": true, "request_key": true, "files": true, "sums": true, "note": true, "more": true, "key": true, "endorsement": true, "statement": true, "fingerprint": true, "check": true,
}

// moreFields are the exact names of the fields of one element of "more" (SignedSums).
var moreFields = map[string]bool{"sums": true, "note": true}

// strictObject reads one JSON object with the names of allowed only, each at most once, and nothing after the closing brace. It returns the raw values.
func strictObject(body []byte, allowed map[string]bool) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, errors.New("the request is not a JSON object")
	}
	seen := map[string]json.RawMessage{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("the request is not well formed: %w", err)
		}
		name, ok := kt.(string)
		if !ok || !allowed[name] {
			return nil, errors.New("the request has a field that is not one of the fields of a request")
		}
		if _, twice := seen[name]; twice {
			return nil, errors.New("the request gives a field twice")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("the request is not well formed: %w", err)
		}
		seen[name] = raw
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, errors.New("the request object is not closed")
	}
	if len(bytes.TrimSpace(body[dec.InputOffset():])) != 0 {
		return nil, errors.New("there is something after the request")
	}
	return seen, nil
}

// DecodeRequest reads one request from body: a single JSON object, with field names that match exactly, no name twice, no unknown name, and nothing
// after the closing brace (review L1).
func DecodeRequest(body []byte) (*Request, error) {
	fields, err := strictObject(body, requestFields)
	if err != nil {
		return nil, err
	}
	if raw, ok := fields["more"]; ok {
		var parts []json.RawMessage
		if err := json.Unmarshal(raw, &parts); err != nil {
			return nil, fmt.Errorf("the request is not the JSON of a request: %w", err)
		}
		for _, p := range parts {
			if _, err := strictObject(p, moreFields); err != nil {
				return nil, err
			}
		}
	}
	var req Request
	d2 := json.NewDecoder(bytes.NewReader(body))
	d2.DisallowUnknownFields()
	if err := d2.Decode(&req); err != nil {
		return nil, fmt.Errorf("the request is not the JSON of a request: %w", err)
	}
	return &req, nil
}
