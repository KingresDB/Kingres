// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contract"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/contracttest"
)

// Every list of the contract takes limit from components/parameters/Limit (1 to 500), and the handler of each reads it with params.page(), which refuses
// anything else, and looks at the errors. The handlers need services to run, so their source is read.
func TestEveryLimitParameterIsChecked(t *testing.T) {
	doc := contracttest.Load(t)
	// an operation with its own declaration of limit would have other bounds than the server checks
	for path, item := range doc.Raw["paths"].(map[string]any) {
		for method, v := range item.(map[string]any) {
			op, ok := v.(map[string]any)
			if !ok {
				continue
			}
			ps, _ := op["parameters"].([]any)
			for _, p := range ps {
				if m := p.(map[string]any); m["name"] == "limit" {
					t.Errorf("%s %s declares its own limit; use components/parameters/Limit", method, path)
				}
			}
		}
	}
	// the functions of this package by name, with the functions and methods each one calls
	calls := map[string][]string{}
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					switch x := c.Fun.(type) {
					case *ast.SelectorExpr:
						calls[fn.Name.Name] = append(calls[fn.Name.Name], x.Sel.Name)
					case *ast.Ident:
						calls[fn.Name.Name] = append(calls[fn.Name.Name], x.Name)
					}
				}
				return true
			})
		}
	}
	var reaches func(from, want string, depth int) bool
	reaches = func(from, want string, depth int) bool {
		for _, c := range calls[from] {
			if c == want || (depth > 0 && reaches(c, want, depth-1)) {
				return true
			}
		}
		return false
	}
	handlers := newEnv(t).srv.handlers()
	n := 0
	for _, op := range contract.Operations() {
		if !op.HasQueryParam("limit") || op.Method != http.MethodGet {
			continue
		}
		h, ok := handlers[op.ID]
		if !ok {
			continue // answered 422 unsupported_operation
		}
		n++
		name := runtime.FuncForPC(reflect.ValueOf(h).Pointer()).Name()
		name = strings.TrimSuffix(name[strings.LastIndex(name, ".")+1:], "-fm")
		if !reaches(name, "page", 2) || !reaches(name, "err", 2) {
			t.Errorf("%s: its handler %s does not read limit with params.page() and params.err()", op.ID, name)
		}
	}
	if n < 30 {
		t.Fatalf("only %d operations take limit", n)
	}
}
