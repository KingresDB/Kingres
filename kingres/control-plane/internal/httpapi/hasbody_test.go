// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// brokenBody is a body of unknown length whose connection breaks before the first byte.
type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, errors.New("connection reset by peer") }

func chunked(body io.Reader) *http.Request {
	r := httptest.NewRequest("PUT", "/x", body)
	r.ContentLength = -1
	return r
}

// A read error on a chunked body is not "no body": the request is a 400 decode error, it is not run as if the client had sent nothing.
func TestAReadErrorOnAChunkedBodyIsADecodeErrorNotNoBody(t *testing.T) {
	if hasBody(chunked(strings.NewReader(""))) {
		t.Error("an empty chunked body is no body")
	}
	if !hasBody(chunked(strings.NewReader(`{"a":1}`))) {
		t.Error("a chunked body with data is a body")
	}
	r := chunked(brokenBody{})
	if !hasBody(r) {
		t.Fatal("a body that cannot be read was taken for no body")
	}
	e := newEnv(t)
	w := httptest.NewRecorder()
	var dst map[string]any
	p := e.srv.decodeJSON(w, r, &dst)
	if p == nil || p.Status != http.StatusBadRequest {
		t.Fatalf("the decode of the broken body: %+v", p)
	}
}
