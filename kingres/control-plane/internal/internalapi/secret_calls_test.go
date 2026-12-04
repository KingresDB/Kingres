// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/fence"
)

// Security review of increment 11, M2: the calls that read the sealed store of the stored LDAP bind password need a member of the cluster, not only a
// certificate of the cluster CA (a removed server whose revocation has not arrived, or a server in the middle of its join, holds one).
func TestSecretReadsNeedAMember(t *testing.T) {
	e := newEnv(t)
	e.pending = map[string]bool{"newcomer": true}
	nm := cert(t, e.ca, "newcomer")
	mm := cert(t, e.ca, "server2")
	for _, key := range []string{"/secret/state", "/secret/fetch"} {
		st, out, err := e.do(e.client(&nm), "POST", key, Version, map[string]any{"id": "ref"})
		if err != nil || st != http.StatusForbidden || out["error"] != "not_member" {
			t.Errorf("POST %s as a non-member: %d %v %v", key, st, out, err)
		}
		st, out, err = e.do(e.client(&mm), "POST", key, Version, map[string]any{"id": "ref"})
		if err != nil || st == http.StatusForbidden {
			t.Errorf("POST %s as a member was refused: %d %v %v", key, st, out, err)
		}
	}
}

// Security review of increment 11, L1: the calls that write the sealed store come from a live task run only.
func TestSecretWritesNeedTheFenceHeader(t *testing.T) {
	for _, k := range []string{"/secret/install", "/secret/promote", "/secret/delete"} {
		if !fenceRequired["POST "+k] {
			t.Errorf("POST %s must be in fenceRequired", k)
		}
	}
	for _, k := range []string{"/secret/state", "/secret/fetch"} {
		if fenceRequired["POST "+k] {
			t.Errorf("POST %s is a read and stays unfenced", k)
		}
	}
	e := newEnv(t)
	lc := cert(t, e.ca, "leader")
	c := e.client(&lc)
	for _, k := range []string{"/secret/install", "/secret/promote", "/secret/delete"} {
		req, _ := http.NewRequest("POST", e.srv.URL+Prefix+k, strings.NewReader("{}"))
		req.Header.Set(HeaderVersion, Version)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("POST %s without the fence header: %d, want 400", k, resp.StatusCode)
		}
		req, _ = http.NewRequest("POST", e.srv.URL+Prefix+k, strings.NewReader("{}"))
		req.Header.Set(HeaderVersion, Version)
		req.Header.Set(fence.Header, "9:1")
		resp, err = c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden {
			t.Errorf("POST %s with the fence header was refused: %d", k, resp.StatusCode)
		}
	}
}
