// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"bytes"
	"net/http"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/apidoc"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// referenceHandlers serves the OpenAPI document of this build (issue 61, ADR 0071). Both operations need a session of any role; the guard
// has already checked it when the handler runs.
func (s *Server) referenceHandlers() map[string]handlerFunc {
	return map[string]handlerFunc{
		"getOpenApiYaml": serveOpenAPI(apidoc.KindYAML, "application/yaml"),
		"getOpenApiJson": serveOpenAPI(apidoc.KindJSON, "application/json"),
	}
}

// serveOpenAPI answers with the embedded bytes of one representation. A request that accepts gzip receives the compressed bytes as they are
// (nothing is compressed at run time); every representation has its own strong ETag, so If-None-Match gives 304 and Range gives 206.
func serveOpenAPI(kind apidoc.Kind, contentType string) handlerFunc {
	return func(_ *call, w http.ResponseWriter, r *http.Request) error {
		zipped := apidoc.IsGzip(r.Header.Get("Accept-Encoding"))
		var body []byte
		var err error
		if zipped {
			body, err = apidoc.Gzip(kind)
		} else {
			body, err = apidoc.Plain(kind)
		}
		var etag string
		if err == nil {
			etag, err = apidoc.ETag(kind, zipped)
		}
		if err != nil {
			return problem.New(problem.InternalError, "The embedded API document cannot be read.")
		}
		h := w.Header()
		h.Set("Content-Type", contentType)
		h.Set("ETag", etag)
		h.Set("Cache-Control", "private, no-cache")
		h.Set("Vary", "Accept-Encoding")
		if zipped {
			h.Set("Content-Encoding", "gzip")
		}
		// No modification time: the build time is not a meaningful modification time of the document.
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
		return nil
	}
}
