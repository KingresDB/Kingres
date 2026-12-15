// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"errors"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/backup/service"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// A request with several mistakes is answered with one entry of errors for each, as a JSON Pointer; a request with one mistake is answered as before.
func TestBackupProblemListsEveryMistake(t *testing.T) {
	many := &service.ValidationErrors{Items: []*service.ValidationError{
		{Field: "s3/endpoint", Message: "the endpoint is not https"},
		{Field: "s3/bucket", Message: "the bucket is a name of 3 to 63 characters"},
		{Field: "encryption", Message: "repository_x: the encryption is none, shared-key or public-key"},
	}}
	var p *problem.Problem
	if err := backupProblem(many); !errors.As(err, &p) || p.Code != problem.ValidationFailed || len(p.Errors) != 3 {
		t.Fatalf("%v", err)
	}
	if p.Errors[0].Field != "/s3/endpoint" || p.Errors[1].Field != "/s3/bucket" || p.Errors[2].Code != "repository_x" || p.Errors[2].Message != "the encryption is none, shared-key or public-key" {
		t.Errorf("errors %+v", p.Errors)
	}
	one := &service.ValidationError{Field: "kind", Message: "the kind of a repository is directory or s3"}
	if err := backupProblem(one); !errors.As(err, &p) || len(p.Errors) != 1 || p.Errors[0].Field != "/kind" {
		t.Errorf("one mistake: %v %+v", err, p)
	}
}
