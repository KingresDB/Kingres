// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package mcpcatalog

import (
	"bytes"
	"testing"
)

func doc() map[string]any {
	return map[string]any{
		"info": map[string]any{"version": "1.2.3"},
		"components": map[string]any{
			"schemas":    map[string]any{"Thing": map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"$ref": "#/components/schemas/Other"}}}, "Other": map[string]any{"type": "string"}},
			"parameters": map[string]any{"Limit": map[string]any{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer"}}},
			"responses":  map[string]any{"Done": map[string]any{"description": "done", "content": map[string]any{"application/json": map[string]any{}}}},
		},
		"paths": map[string]any{
			"/things/{id}": map[string]any{
				"parameters": []any{map[string]any{"name": "id", "in": "path", "schema": map[string]any{"type": "string"}}},
				"get": map[string]any{"operationId": "getThing", "summary": "One thing", "tags": []any{"Things"},
					"parameters": []any{map[string]any{"$ref": "#/components/parameters/Limit"}, map[string]any{"name": "X-H", "in": "header"}},
					"responses":  map[string]any{"200": map[string]any{"$ref": "#/components/responses/Done"}, "404": map[string]any{"description": "no"}}},
				"put": map[string]any{"operationId": "putThing", "requestBody": map[string]any{"required": true, "content": map[string]any{"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/Thing"}}}},
					"responses": map[string]any{"204": map[string]any{"description": "stored"}}},
			},
			"/files": map[string]any{
				"post": map[string]any{"operationId": "upload", "requestBody": map[string]any{"content": map[string]any{"application/octet-stream": map[string]any{}}},
					"responses": map[string]any{"200": map[string]any{"description": "csv", "content": map[string]any{"text/csv": map[string]any{}}}}},
			},
		},
	}
}

func TestBuildAndLoad(t *testing.T) {
	gz, err := Build(doc())
	if err != nil {
		t.Fatal(err)
	}
	again, _ := Build(doc())
	if !bytes.Equal(gz, again) {
		t.Fatal("the same contract must give the same bytes")
	}
	c, err := Load(gz)
	if err != nil {
		t.Fatal(err)
	}
	if c.Revision != "1.2.3" || len(c.Operations) != 3 || c.Schemas["Thing"] == nil {
		t.Fatalf("catalog = %+v", c)
	}
	g := c.Operations["getThing"]
	if len(g.Parameters) != 2 || g.Parameters[0].Name != "id" || !g.Parameters[0].Required || g.Parameters[1].Name != "limit" {
		t.Fatalf("parameters = %+v (the header must be left out, the path parameter required)", g.Parameters)
	}
	if g.Responses["200"].Description != "done" || len(g.Responses) != 1 {
		t.Fatalf("responses = %+v (only 2xx, references resolved)", g.Responses)
	}
	if !g.JSONBody() || !g.JSONAnswer() {
		t.Fatal("getThing is JSON both ways")
	}
	p := c.Operations["putThing"]
	if p.RequestBody == nil || !p.RequestBody.Required || p.RequestBody.Schema == nil {
		t.Fatalf("putThing body = %+v", p.RequestBody)
	}
	if refs := SchemaRefs(p.RequestBody.Schema); len(refs) != 1 || refs[0] != "Thing" {
		t.Fatalf("refs = %v", refs)
	}
	if refs := SchemaRefs(c.Schemas["Thing"]); len(refs) != 1 || refs[0] != "Other" {
		t.Fatalf("refs of Thing = %v", refs)
	}
	u := c.Operations["upload"]
	if u.JSONBody() || u.JSONAnswer() {
		t.Fatal("upload takes bytes and answers CSV")
	}
}

func TestBuildRefusesBrokenContracts(t *testing.T) {
	d := doc()
	delete(d, "info")
	if _, err := Build(d); err == nil {
		t.Fatal("no info.version must be refused")
	}
	d = doc()
	d["paths"].(map[string]any)["/x"] = map[string]any{"get": map[string]any{"operationId": "getThing", "responses": map[string]any{}}}
	if _, err := Build(d); err == nil {
		t.Fatal("a repeated operationId must be refused")
	}
	d = doc()
	d["paths"].(map[string]any)["/y"] = map[string]any{"get": map[string]any{"operationId": "y", "parameters": []any{map[string]any{"$ref": "#/components/parameters/Nope"}}}}
	if _, err := Build(d); err == nil {
		t.Fatal("a dangling reference must be refused")
	}
}
