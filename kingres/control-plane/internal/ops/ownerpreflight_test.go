// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

type roleRemote map[string]any // server -> [][]any rows, or an error

func (r roleRemote) Query(_ context.Context, server, _, _ string) ([][]any, error) {
	switch v := r[server].(type) {
	case error:
		return nil, v
	case [][]any:
		return v, nil
	}
	return nil, errors.New("unknown server")
}

func TestOwnerOnEveryServer(t *testing.T) {
	servers := []OtherServer{{ID: "kc3-n2"}, {ID: "kc3-n3"}}
	has := [][]any{{int64(1)}}
	o := &Ops{Remote: roleRemote{"kc3-n2": [][]any{}, "kc3-n3": has}}
	err := o.ownerOnEveryServer(context.Background(), "app_owner", servers)
	var p *problem.Problem
	if !errors.As(err, &p) || p.Code != problem.Unprocessable {
		t.Fatalf("a missing role is 422 unprocessable: %v", err)
	}
	for _, want := range []string{"app_owner", "kc3-n2", "PATCH /api/v1/roles/app_owner"} {
		if !strings.Contains(p.Detail, want) {
			t.Errorf("the refusal does not say %q: %s", want, p.Detail)
		}
	}
	o.Remote = roleRemote{"kc3-n2": has, "kc3-n3": has}
	if err := o.ownerOnEveryServer(context.Background(), "app_owner", servers); err != nil {
		t.Fatalf("the role is on every server: %v", err)
	}
	// A server that cannot be asked is not judged: the task waits for it.
	o.Remote = roleRemote{"kc3-n2": errors.New("unreachable"), "kc3-n3": has}
	if err := o.ownerOnEveryServer(context.Background(), "app_owner", servers); err != nil {
		t.Fatalf("an unreachable server is not a refusal: %v", err)
	}
	o.Remote = nil
	if err := o.ownerOnEveryServer(context.Background(), "app_owner", servers); err != nil {
		t.Fatalf("no way to ask: %v", err)
	}
}
