// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package pgconfig

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A refused request is answered with the code of its first problem and a list of every problem in errors, so that it is corrected once.
func TestARefusedRequestListsEveryProblem(t *testing.T) {
	ps := []api.ConfigProblem{
		{Index: 0, Pointer: "/changes/0/name", Code: "config_parameter_unknown", Message: "PostgreSQL on this server has no parameter foo."},
		{Index: 1, Pointer: "/changes/1/value", Code: "config_value_invalid", Message: "not a number"},
		{Index: 2, Pointer: "/changes/2/name", Code: "config_parameter_managed", Message: "bar is managed"},
	}
	var p *problem.Problem
	if err := asProblem(ps); !errors.As(err, &p) || p.Code != problem.ConfigParameterUnknown || len(p.Errors) != 3 {
		t.Fatalf("%v", err)
	}
	if p.Errors[1].Field != "/changes/1/value" || p.Errors[1].Code != "invalid_value" || p.Errors[2].Code != "config_parameter_managed" {
		t.Errorf("errors %+v", p.Errors)
	}
	// one problem: the answer is what it was, without a list
	if err := asProblem(ps[:1]); !errors.As(err, &p) || p.Code != problem.ConfigParameterUnknown || len(p.Errors) != 0 {
		t.Errorf("one problem: %v %+v", err, p)
	}
	// a value that is not valid first: validation_failed with all of them
	if err := asProblem([]api.ConfigProblem{ps[1], ps[2]}); !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 2 {
		t.Errorf("value first: %v %+v", err, p)
	}
	if asProblem(nil) != nil {
		t.Error("no problem")
	}
}
