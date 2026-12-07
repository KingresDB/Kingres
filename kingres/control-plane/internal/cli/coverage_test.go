// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cli

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/spec"
)

// TestEveryOperationIsCoveredOrListed is the check that keeps the CLI in step
// with the contract: every operation of the contract is called by a command
// (Command.Ops) or is listed in notCovered with a reason. A new operation
// fails here until the writer decides which of the two it is.
func TestEveryOperationIsCoveredOrListed(t *testing.T) {
	cov := CoveredBy()
	nc := NotCovered()
	ids := map[string]bool{}
	for _, o := range contract.Operations() {
		ids[o.ID] = true
		switch {
		case len(cov[o.ID]) == 0 && nc[o.ID] == "":
			t.Errorf("operation %s (%s %s) has no command and is not in notCovered (internal/cli/coverage.go): add a command to commands.go, or list it with a reason", o.ID, o.Method, o.Path)
		case len(cov[o.ID]) > 0 && nc[o.ID] != "":
			t.Errorf("operation %s is called by %v and is also in notCovered: remove it from the list", o.ID, cov[o.ID])
		}
	}
	for id := range cov {
		if !ids[id] {
			t.Errorf("a command names the operation %q, which the contract does not have", id)
		}
	}
	for id := range nc {
		if !ids[id] {
			t.Errorf("notCovered lists %q, which the contract does not have any more: remove it", id)
		}
	}
}

func TestCommandNamesAreUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, c := range Commands() {
		if seen[c.Name] {
			t.Errorf("command %q is defined twice", c.Name)
		}
		seen[c.Name] = true
		if c.Short == "" {
			t.Errorf("command %q has no short text", c.Name)
		}
	}
}

// ---- the specs against the contract ----

func loadContract(t *testing.T) *spec.Document {
	t.Helper()
	// Beside the source, or, for a prebuilt test binary that runs outside the tree (the WSL runs of run-integration.ps1), the copy that the script stages
	// and names in KINGRES_CONTRACT.
	path := "../../../api/openapi.yaml"
	if _, err := os.Stat(path); err != nil {
		if p := os.Getenv("KINGRES_CONTRACT"); p != "" {
			path = p
		}
	}
	doc, err := spec.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func deref(doc *spec.Document, v any) map[string]any {
	for i := 0; i < 16; i++ {
		m, _ := v.(map[string]any)
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		var cur any = doc.Raw
		for _, p := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			cm, _ := cur.(map[string]any)
			cur = cm[strings.ReplaceAll(strings.ReplaceAll(p, "~1", "/"), "~0", "~")]
		}
		v = cur
	}
	return nil
}

// opNode finds the operation object of an operation id.
func opNode(doc *spec.Document, id string) map[string]any {
	paths, _ := doc.Raw["paths"].(map[string]any)
	for _, p := range paths {
		pm, _ := p.(map[string]any)
		for _, o := range pm {
			om, _ := o.(map[string]any)
			if om["operationId"] == id {
				return om
			}
		}
	}
	return nil
}

// props returns the members of an object schema; allOf is merged, and the
// members of every branch of oneOf and anyOf are taken (a member that one of
// the alternatives has is accepted).
func props(doc *spec.Document, schema any) map[string]any {
	out := map[string]any{}
	s := deref(doc, schema)
	if s == nil {
		return out
	}
	if p, ok := s["properties"].(map[string]any); ok {
		for k, v := range p {
			out[k] = v
		}
	}
	for _, key := range []string{"allOf", "oneOf", "anyOf"} {
		if l, ok := s[key].([]any); ok {
			for _, b := range l {
				for k, v := range props(doc, b) {
					out[k] = v
				}
			}
		}
	}
	return out
}

// has says whether a dotted path leads through members of the schema; an array
// is entered through its items.
func has(doc *spec.Document, schema any, path string) bool {
	cur := schema
	for _, seg := range strings.Split(path, ".") {
		cur = enterItems(doc, cur)
		next, ok := props(doc, cur)[seg]
		if !ok {
			return false
		}
		cur = next
	}
	return true
}

func enterItems(doc *spec.Document, schema any) any {
	for i := 0; i < 8; i++ {
		s := deref(doc, schema)
		if it, ok := s["items"]; ok {
			schema = it
			continue
		}
		for _, key := range []string{"oneOf", "anyOf"} {
			if l, ok := s[key].([]any); ok {
				for _, b := range l {
					if bm := deref(doc, b); bm != nil && bm["items"] != nil {
						return enterItems(doc, bm)
					}
				}
			}
		}
		return schema
	}
	return schema
}

func requestSchema(doc *spec.Document, op map[string]any) any {
	rb := deref(doc, op["requestBody"])
	c, _ := rb["content"].(map[string]any)
	j, _ := c["application/json"].(map[string]any)
	return j["schema"]
}

func responseSchema(doc *spec.Document, op map[string]any) any {
	rs, _ := op["responses"].(map[string]any)
	var codes []string
	for k := range rs {
		if strings.HasPrefix(k, "2") {
			codes = append(codes, k)
		}
	}
	sort.Strings(codes)
	for _, k := range codes {
		r := deref(doc, rs[k])
		c, _ := r["content"].(map[string]any)
		if j, ok := c["application/json"].(map[string]any); ok {
			return j["schema"]
		}
	}
	return nil
}

// TestSpecsMatchTheContract checks, for every command that is a Spec, that it
// fills exactly the path parameters of its operation, names only query
// parameters the operation declares, and sets only body members and shows only
// columns that the schemas of the contract have. A renamed or removed member
// of the contract fails here, not in front of an operator.
func TestSpecsMatchTheContract(t *testing.T) {
	doc := loadContract(t)
	ops := map[string]contract.Operation{}
	for _, o := range contract.Operations() {
		ops[o.ID] = o
	}
	for _, s := range specs {
		t.Run(s.Name, func(t *testing.T) {
			op, ok := ops[s.Op]
			if !ok {
				t.Fatalf("operation %s is not in the contract", s.Op)
			}
			// Path parameters.
			got := map[string]bool{}
			for _, a := range s.Args {
				switch {
				case a.Kind == ArgDatabase:
					got["databaseName"] = true
				case a.Kind == ArgSchema:
					got["databaseName"], got["schemaName"] = true, true
				case a.Kind == ArgTable:
					got["databaseName"], got["schemaName"], got["tableName"] = true, true, true
				case a.Path != "":
					got[a.Path] = true
				}
			}
			for _, p := range op.PathParams {
				if !got[p] {
					t.Errorf("path parameter %q of %s is not filled by an argument", p, s.Op)
				}
			}
			for p := range got {
				found := false
				for _, q := range op.PathParams {
					found = found || p == q
				}
				if !found {
					t.Errorf("the command fills path parameter %q, which %s does not have", p, s.Op)
				}
			}
			// Query parameters.
			var queries []string
			for _, f := range s.Flags {
				if f.Query != "" {
					queries = append(queries, f.Query)
				}
			}
			for _, a := range s.Args {
				if a.Query != "" {
					queries = append(queries, a.Query)
				}
				if a.AlsoQuery != "" {
					queries = append(queries, a.AlsoQuery)
				}
			}
			if s.Paged {
				queries = append(queries, "limit", "cursor")
			}
			for _, q := range queries {
				if !op.HasQueryParam(q) {
					t.Errorf("%s has no query parameter %q (it has %v)", s.Op, q, op.QueryParams)
				}
			}
			node := opNode(doc, s.Op)
			if node == nil {
				t.Fatalf("no operation node for %s", s.Op)
			}
			// Request members.
			var members []string
			for _, f := range s.Flags {
				if f.Body != "" {
					members = append(members, f.Body)
				}
			}
			for _, a := range s.Args {
				if a.Body != "" {
					members = append(members, a.Body)
				}
				if a.AlsoBody != "" {
					members = append(members, a.AlsoBody)
				}
			}
			for k := range s.Fixed {
				members = append(members, k)
			}
			if s.Secret != nil {
				members = append(members, s.Secret.Body)
			}
			if len(members) > 0 || s.SendBody {
				rs := requestSchema(doc, node)
				if rs == nil {
					t.Fatalf("%s has no JSON request body, but the command sends one", s.Op)
				}
				for _, m := range members {
					if !has(doc, rs, m) {
						t.Errorf("the request of %s has no member %q", s.Op, m)
					}
				}
			}
			// Columns.
			if len(s.Cols) > 0 {
				resp := responseSchema(doc, node)
				if resp == nil {
					t.Fatalf("%s has no JSON answer, but the command shows columns", s.Op)
				}
				base := resp
				key := firstNonEmpty(s.Items, "items")
				if it, ok := props(doc, resp)[key]; ok {
					if _, isList := deref(doc, it)["items"]; isList || deref(doc, it)["type"] == "array" {
						base = deref(doc, it)["items"]
					}
				}
				for _, c := range s.Cols {
					if !has(doc, base, c.Path) {
						t.Errorf("the answer of %s has no member %q (column %q)", s.Op, c.Path, c.Head)
					}
				}
			}
		})
	}
}

// TestTaskColumnsMatchTheContract checks the columns used for tasks.
func TestTaskColumnsMatchTheContract(t *testing.T) {
	doc := loadContract(t)
	task := map[string]any{"$ref": "#/components/schemas/Task"}
	for _, c := range taskCols {
		if !has(doc, task, c.Path) {
			t.Errorf("Task has no member %q", c.Path)
		}
	}
}

// TestCodeCommandsUseOperationsOfTheContract: every operation that a
// hand-written command names exists (covered by TestEveryOperationIsCoveredOrListed)
// and the bodies they build use members of the request schemas.
func TestCodeCommandBodiesMatchTheContract(t *testing.T) {
	doc := loadContract(t)
	check := func(op string, members ...string) {
		node := opNode(doc, op)
		if node == nil {
			t.Fatalf("no operation %s", op)
		}
		rs := requestSchema(doc, node)
		for _, m := range members {
			if !has(doc, rs, m) {
				t.Errorf("the request of %s has no member %q", op, m)
			}
		}
	}
	check("login", "username", "password", "issueToken")
	check("createDataUpload", "purpose", "sizeBytes", "fileName", "sha256")
	check("importTable", "uploadId")
	check("importDatabase", "uploadId")
	check("previewConfigChange", "changes", "expectedRevision")
	check("applyConfigChange", "changes", "expectedRevision")
	check("createInclusionProof", "schema", "table", "primaryKey", "op", "ledgerTxId")
	check("executeQuery", "database", "sql", "rowLimit", "timeoutMs")
	// A configuration item.
	item := map[string]any{"$ref": "#/components/schemas/ConfigChangeItem"}
	for _, m := range []string{"level", "name", "scopeId", "value"} {
		if !has(doc, item, m) {
			t.Errorf("ConfigChangeItem has no member %q", m)
		}
	}
	// The task detail that names an export file.
	if got := exportIDOf2(t); got != "42" {
		t.Errorf("exportIDOf = %q", got)
	}
}

func exportIDOf2(t *testing.T) string {
	id, err := exportIDOf([]byte(`{"detail":"transfer 42"}`))
	if err != nil {
		t.Fatal(err)
	}
	return id
}
