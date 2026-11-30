// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package internalapi

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pki"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/relay"
)

// The upgrade calls are the leader's alone, and the table says so: the version stays 1 (the calls are additive).
func TestTheUpgradeCallsAreLeaderOnly(t *testing.T) {
	for _, k := range []string{"POST /upgrade/receive", "POST /upgrade/verify", "GET /upgrade/status", "POST /upgrade/install", "POST /upgrade/keys", "POST /upgrade/clean"} {
		if p, ok := Calls[k]; !ok || p != LeaderOnly {
			t.Errorf("%s: policy %v (present %v), want LeaderOnly", k, p, ok)
		}
	}
	if Version != "1" {
		t.Errorf("the internal version is %q: adding the upgrade calls does not change it", Version)
	}
	// receive has a body of its own and is not dispatched to Handle
	if handled["POST /upgrade/receive"] {
		t.Error("receive is handled by the generic dispatch")
	}
	for _, k := range []string{"POST /upgrade/verify", "GET /upgrade/status", "POST /upgrade/install", "POST /upgrade/keys", "POST /upgrade/clean"} {
		if !handled[k] {
			t.Errorf("%s is not dispatched", k)
		}
	}
}

type upgradeEnv struct {
	*env
	frames  []UpgradeFrame
	bytes   []int64
	handled []string
}

func newUpgradeEnv(t *testing.T) *upgradeEnv {
	t.Helper()
	ca, err := pki.CreateCA(filepath.Join(t.TempDir(), "pki"), "t", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	u := &upgradeEnv{env: &env{ca: ca, t: t, leader: "leader"}}
	be := Backend{
		Self: "leader", Leader: func() string { return "leader" }, Revoked: ca.Revoked,
		UpgradeReceive: func(_ context.Context, peer string, f UpgradeFrame, body io.Reader) (any, error) {
			n, _ := io.Copy(io.Discard, body)
			u.frames = append(u.frames, f)
			u.bytes = append(u.bytes, n)
			return map[string]any{"skipped": false, "peer": peer}, nil
		},
		Handle: func(_ context.Context, key, peer string, body []byte) (any, error) {
			u.handled = append(u.handled, key+"@"+peer+":"+string(body))
			return map[string]bool{"ok": true}, nil
		},
	}
	s := httptest.NewUnstartedServer(New(ca, be, nil, nil))
	s.TLS = TLSConfig(cert(t, ca, "leader"))
	s.StartTLS()
	t.Cleanup(s.Close)
	u.srv = s
	return u
}

func (u *upgradeEnv) receive(c *http.Client, frame any, body io.Reader) (int, string) {
	var buf bytes.Buffer
	switch f := frame.(type) {
	case []byte:
		buf.Write(f)
	default:
		if err := relay.WriteFrame(&buf, frame); err != nil {
			u.t.Fatal(err)
		}
	}
	var rd io.Reader = &buf
	if body != nil {
		rd = io.MultiReader(&buf, body)
	}
	req, _ := http.NewRequest("POST", u.srv.URL+Prefix+"/upgrade/receive", rd)
	req.Header.Set(HeaderVersion, Version)
	resp, err := c.Do(req)
	if err != nil {
		u.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A file of 20 MiB reaches the backend whole (the 16 MiB limit of the other calls does not apply), with the frame and the name of the leader from the certificate.
func TestUpgradeReceiveHasNoSizeLimitAndNamesThePeer(t *testing.T) {
	u := newUpgradeEnv(t)
	leader := cert(t, u.ca, "leader")
	size := int64(20 << 20)
	f := UpgradeFrame{Version: "0.3.0", Major: 18, Name: "kingres_0.3.0+pg18-1_amd64.deb", Size: size, SHA256: "00"}
	st, out := u.receive(u.client(&leader), f, io.LimitReader(zeros{}, size))
	if st != 200 {
		t.Fatalf("status %d: %s", st, out)
	}
	if len(u.frames) != 1 || u.frames[0] != f || u.bytes[0] != size+1 && u.bytes[0] != size {
		t.Errorf("the backend saw %+v and %v bytes", u.frames, u.bytes)
	}
}

// Only the leader may send a file; a broken frame and a server without the backend are refused before any byte is kept.
func TestUpgradeReceiveRefusals(t *testing.T) {
	u := newUpgradeEnv(t)
	other := cert(t, u.ca, "server2")
	if st, _ := u.receive(u.client(&other), UpgradeFrame{Version: "0.3.0", Major: 18, Name: "x"}, nil); st != http.StatusForbidden {
		t.Errorf("a server that is not the leader: %d", st)
	}
	leader := cert(t, u.ca, "leader")
	if st, _ := u.receive(u.client(&leader), []byte("not a frame"), nil); st != http.StatusBadRequest && st != http.StatusRequestEntityTooLarge {
		t.Errorf("a broken frame: %d", st)
	}
	if st, _ := u.receive(u.client(nil), UpgradeFrame{}, nil); st != http.StatusUnauthorized {
		t.Errorf("no certificate: %d", st)
	}
	if len(u.frames) != 0 {
		t.Errorf("the backend was reached: %+v", u.frames)
	}
	// the version header is checked for this call as for every other
	req, _ := http.NewRequest("POST", u.srv.URL+Prefix+"/upgrade/receive", nil)
	req.Header.Set(HeaderVersion, "2")
	resp, err := u.client(&leader).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("another version: %d", resp.StatusCode)
	}
}

// The calls with a JSON body go to the backend with the name of the caller; a GET carries its query.
func TestUpgradeCallsReachTheHandler(t *testing.T) {
	u := newUpgradeEnv(t)
	leader := cert(t, u.ca, "leader")
	c := u.client(&leader)
	if st, _, err := u.do(c, "POST", "/upgrade/verify", Version, map[string]any{"version": "0.3.0"}); err != nil || st != 200 {
		t.Fatalf("verify: %d %v", st, err)
	}
	if st, _, err := u.do(c, "GET", "/upgrade/status?key=k1&version=0.3.0&major=18", Version, nil); err != nil || st != 200 {
		t.Fatalf("status: %d %v", st, err)
	}
	if len(u.handled) != 2 || u.handled[0] != `POST /upgrade/verify@leader:{"version":"0.3.0"}` || u.handled[1] != "GET /upgrade/status@leader:key=k1&version=0.3.0&major=18" {
		t.Errorf("the handler saw %q", u.handled)
	}
	other := cert(t, u.ca, "server2")
	if st, _, _ := u.do(u.client(&other), "POST", "/upgrade/install", Version, map[string]any{}); st != http.StatusForbidden {
		t.Errorf("install from a server that is not the leader: %d", st)
	}
}
