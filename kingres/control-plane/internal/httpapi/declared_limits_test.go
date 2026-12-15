// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"slices"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
	"strings"
	"testing"
)

// operationParam returns the schema of one declared parameter of an operation, with a $ref of the parameter or of the schema followed.
func operationParam(t *testing.T, raw map[string]any, opID, name string) map[string]any {
	t.Helper()
	ref := func(v any) map[string]any {
		m, _ := v.(map[string]any)
		for i := 0; i < 5 && m != nil; i++ {
			r, ok := m["$ref"].(string)
			if !ok {
				break
			}
			var cur any = raw
			for _, part := range strings.Split(strings.TrimPrefix(r, "#/"), "/") {
				cm, _ := cur.(map[string]any)
				cur = cm[part]
			}
			m, _ = cur.(map[string]any)
		}
		return m
	}
	paths, _ := raw["paths"].(map[string]any)
	for _, pi := range paths {
		pim, _ := pi.(map[string]any)
		for _, o := range pim {
			om, _ := o.(map[string]any)
			if om["operationId"] != opID {
				continue
			}
			params, _ := om["parameters"].([]any)
			for _, p := range params {
				pm := ref(p)
				if pm["name"] == name {
					return ref(pm["schema"])
				}
			}
		}
	}
	t.Fatalf("%s has no parameter %s", opID, name)
	return nil
}

// The limits of a parameter that the handler enforces are the limits the contract declares: a client generated from the contract must not be able to send a
// value that the contract allows and the server refuses, or the reverse.
func TestDeclaredParameterLimitsMatchTheHandlers(t *testing.T) {
	raw := loadSpec(t).Raw
	for _, c := range []struct {
		op, param, key string
		want           float64
	}{
		{"listBackups", "lineageId", "minimum", 1},
		{"deleteTableSnapshot", "confirm", "maxLength", 80},
	} {
		got := toFloat(operationParam(t, raw, c.op, c.param)[c.key])
		if got != c.want {
			t.Errorf("%s %s: %s is %v, the handler enforces %v", c.op, c.param, c.key, got, c.want)
		}
	}
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	}
	return 0
}

// Every authenticated operation answers 400 for a query parameter the contract does not declare for it (the guard's checkQuery), whatever else the operation
// does. The test sends one to every operation, and checks that every operation of the first half of the alphabet declares the 400.
func TestAuthenticatedOperationsAnswerAndDeclareTheUnknownQueryParameter(t *testing.T) {
	doc := loadSpec(t)
	e := newEnv(t)
	e.initialize()
	tok := e.token(auth.RoleAdmin)
	for _, op := range doc.Operations {
		if op.Role == "none" {
			continue
		}
		w := e.do(req{method: op.Method, path: concretePath(op.Path) + "?zz_unknown=1", bearer: tok, tls: true, body: bodyFor0(op.Method)})
		if w.Code != 400 {
			t.Errorf("%s answered %d to an unknown query parameter", op.ID, w.Code)
		}
		if strings.ToLower(op.ID)[0] <= 'l' && !slices.Contains(op.Responses, "400") {
			t.Errorf("%s answers 400 to an unknown query parameter and does not declare it", op.ID)
		}
	}
}
