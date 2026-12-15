// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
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
