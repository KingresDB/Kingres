// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package wire

import (
	"encoding/json"
	"strings"
	"testing"
)

// The request that creates the instance of a joining server carries the cluster's extra preload libraries; without any, the field is not sent (an older
// leader and a newer server, or the other way round, understand each other).
func TestCreateInstanceRequestCarriesThePreloadExtras(t *testing.T) {
	b, err := json.Marshal(CreateInstanceRequest{ClusterName: "c", PreloadExtra: []string{"pgaudit", "pg_cron"}})
	if err != nil || !strings.Contains(string(b), `"preloadExtra":["pgaudit","pg_cron"]`) {
		t.Fatalf("%s %v", b, err)
	}
	var back CreateInstanceRequest
	if err := json.Unmarshal(b, &back); err != nil || strings.Join(back.PreloadExtra, ",") != "pgaudit,pg_cron" {
		t.Fatalf("%+v %v", back, err)
	}
	b, _ = json.Marshal(CreateInstanceRequest{ClusterName: "c"})
	if strings.Contains(string(b), "preloadExtra") {
		t.Fatalf("an empty list is sent: %s", b)
	}
	if err := json.Unmarshal([]byte(`{"clusterName":"c"}`), &back); err != nil {
		t.Fatal(err)
	}
}
