// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcsettings"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
)

// nested builds {"a":{"b":v}} for the name "a.b".
func nested(name string, v any) []byte {
	parts := strings.Split(name, ".")
	var cur any = v
	for i := len(parts) - 1; i >= 0; i-- {
		cur = map[string]any{parts[i]: cur}
	}
	b, _ := json.Marshal(cur)
	return b
}

// The limits that the server enforces are the limits that the contract declares: the cluster settings of change data capture (the table of package cdcsettings is the
// source of the server), and the limits of a storage request and of a partition policy that the handlers check.
func TestDeclaredLimitsAreTheLimitsOfTheServer(t *testing.T) {
	chk := contracttest.NewChecker(t)
	for _, st := range cdcsettings.Table {
		if st.Kind != cdcsettings.Int || st.Host {
			continue
		}
		for _, c := range []struct {
			v  int64
			ok bool
		}{{st.Min, true}, {st.Max, true}, {st.Min - 1, false}, {st.Max + 1, false}} {
			err := chk.Schema("CdcSettingsUpdate", nested(st.Name, c.v))
			if (err == nil) != c.ok {
				t.Errorf("CdcSettingsUpdate %s = %d: contract answers %v, the server's table allows %d to %d", st.Name, c.v, err, st.Min, st.Max)
			}
		}
	}
	cases := []struct {
		schema, body string
		ok           bool
	}{
		{"TableStorageRequest", `{"accessMethod":"columnar","stripeRowCount":10000000}`, true},
		{"TableStorageRequest", `{"accessMethod":"columnar","stripeRowCount":10000001}`, false},
		{"TableStorageRequest", `{"accessMethod":"columnar","chunkRowCount":100000}`, true},
		{"TableStorageRequest", `{"accessMethod":"columnar","chunkRowCount":100001}`, false},
		{"PartitionStorageRequest", `{"accessMethod":"columnar","sortBy":["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p"]}`, true},
		{"PartitionStorageRequest", `{"accessMethod":"columnar","sortBy":["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q"]}`, false},
		{"PartitionPolicyRequest", `{"partitionEvery":"P1D","compressionLevel":19}`, true},
		{"PartitionPolicyRequest", `{"partitionEvery":"P1D","compressionLevel":20}`, false},
		{"PartitionPolicyRequest", `{"partitionEvery":"P1D","compressionLevel":0}`, false},
		{"PartitionPolicyRequest", `{"partitionEvery":"P1D","timezone":"` + strings.Repeat("a", 65) + `"}`, false},
	}
	for _, c := range cases {
		if err := chk.Schema(c.schema, []byte(c.body)); (err == nil) != c.ok {
			t.Errorf("%s %s: contract answers %v, want valid=%v", c.schema, c.body, err, c.ok)
		}
	}
}
