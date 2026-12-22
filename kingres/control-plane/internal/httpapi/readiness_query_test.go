// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadinessQuerySelectors(t *testing.T) {
	for _, c := range []struct {
		query string
		ok    bool
	}{
		{"changeId=7", true}, {"revision=5", true}, {"taskId=9", true},
		{"", false}, {"changeId=7&taskId=9", false}, {"changeId=0", false}, {"revision=abc", false}, {"taskId=-1", false},
		{"changeId=7&database=" + strings.Repeat("x", 64), false},
	} {
		q, p := readinessQueryOf(httptest.NewRequest("GET", "/api/v1/config/readiness?"+c.query, nil))
		if (p == nil) != c.ok {
			t.Errorf("%q: problem %v, want ok=%v", c.query, p, c.ok)
		}
		_ = q
	}
	q, p := readinessQueryOf(httptest.NewRequest("GET", "/api/v1/config/readiness?revision=5&serverIds=a,%20b,,c&database=sales", nil))
	if p != nil || q.Revision != 5 || len(q.Servers) != 3 || q.Servers[1] != "b" || q.Database != "sales" {
		t.Errorf("%+v %v", q, p)
	}
}
