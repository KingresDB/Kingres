// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hbaFiles lists every pg_hba.conf under the data directory of a node (the instances of the node: its own, its standbys).
func hbaFiles(root string) []string {
	var out []string
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && info.Name() == "pg_hba.conf" {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// waitHBA waits until every pg_hba.conf of every node holds (want true) or lacks (want false) the text.
func (r *liveRig) waitHBA(text string, want bool, d time.Duration) {
	r.t.Helper()
	deadline := time.Now().Add(d)
	var bad string
	for time.Now().Before(deadline) {
		bad = ""
		files := 0
		for _, n := range r.c.Nodes {
			for _, f := range hbaFiles(n.DataDir) {
				files++
				b, err := os.ReadFile(f)
				if err != nil {
					continue
				}
				if strings.Contains(string(b), text) != want {
					bad = f
				}
			}
		}
		if bad == "" && files > 0 {
			return
		}
		time.Sleep(2 * time.Second)
	}
	r.t.Fatalf("pg_hba.conf %s does not %s %q", bad, map[bool]string{true: "hold", false: "lack"}[want], text)
}

// The outgoing transfer with targetAddresses (0.4.1, the rules of the access of the role of the transfer): without addresses and without the acknowledgement the start is
// refused; with the address of the target it streams, every instance of every server holds the rules of the role of the transfer, and the abandon takes them away.
func TestLiveTransferWithTargetAddressesWritesAndRemovesTheRules(t *testing.T) {
	r := newLiveRig(t, 3, false)
	st, out := r.leader.Do("POST", "/live-transfers", map[string]any{"databaseName": "ltx", "mode": "push", "connectionId": r.conn, "acknowledge": []string{"trusted_target"}}, nil)
	if st != 422 || !strings.Contains(fmt.Sprint(out), "transfer_role_any_address") {
		t.Fatalf("a start without addresses and without the acknowledgement: %d %v", st, out)
	}
	res := r.leader.Expect(201, "POST", "/live-transfers", map[string]any{"databaseName": "ltx", "mode": "push", "connectionId": r.conn, "acknowledge": []string{"trusted_target"}, "targetAddresses": []string{"127.0.0.1/32"}})
	id := int64(res["transferId"].(float64))
	r.waitState(id, 6*time.Minute, "streaming")
	tgt := r.ext.admin("landing")
	r.waitTargetCount(tgt, "public.orders", 300, time.Minute)
	role := fmt.Sprintf("kingres_xfer_%d", id)
	r.waitHBA(role, true, 2*time.Minute)
	r.waitHBA("127.0.0.1/32", true, time.Minute)
	r.leader.Expect(200, "POST", fmt.Sprintf("/live-transfers/%d/abandon", id), map[string]any{"removeTargetTables": true})
	r.waitState(id, 3*time.Minute, "abandoned")
	r.waitHBA(role, false, 3*time.Minute)
}
