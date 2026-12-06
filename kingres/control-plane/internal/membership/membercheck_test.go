// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package membership

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/internalapi"
)

// The answer of the leader to POST /member/check (0.3.1): true for a member, false for a server that is not one (never listed, or removed), and 503 when the list cannot be
// read (a refusal, never an answer); a body that is not the request is a bad request.
func TestAnswerMemberCheck(t *testing.T) {
	list := map[string]bool{"db2": true}
	is := func(_ context.Context, id string) (bool, error) { return list[id], nil }
	for _, tc := range []struct {
		id   string
		want bool
	}{{"db2", true}, {"removed", false}, {"", false}} {
		got, err := answerMemberCheck(context.Background(), []byte(`{"id":"`+tc.id+`"}`), is)
		if err != nil {
			t.Fatalf("%q: %v", tc.id, err)
		}
		if a, ok := got.(MemberCheckAnswer); !ok || a.Member != tc.want {
			t.Errorf("%q: %v, want member=%v", tc.id, got, tc.want)
		}
	}
	broken := func(context.Context, string) (bool, error) { return true, errors.New("the system database is stopped") }
	_, err := answerMemberCheck(context.Background(), []byte(`{"id":"db2"}`), broken)
	var ce *internalapi.CallError
	if !errors.As(err, &ce) || ce.Status != http.StatusServiceUnavailable {
		t.Errorf("a list that cannot be read: %v, want a 503 call error (and never member=true)", err)
	}
	if _, err := answerMemberCheck(context.Background(), []byte(`not json`), is); err == nil {
		t.Error("a body that is not JSON was answered")
	}
}
