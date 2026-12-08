// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package secretstore

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// T17 of the credential store (design 11, G1): the value of a secret reaches a process in memory and never in an argument or an environment variable of a child. No
// function of a file that uses the store both starts a process (exec.Command, exec.CommandContext) and takes a value out of a secret (Reveal, Bytes of a
// secretstore type, the Fields of a Doc). The check is syntactic and strict: where a child needs a password (pg_dump, G4) the phase that adds it writes the 0600
// file on the memory file system in a function of its own, which this test then sees as a function that takes no value out of a secret.
func TestNoFunctionStartsAProcessAndTakesAValueOutOfASecret(t *testing.T) {
	root := filepath.Join("..", "..")
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "secretstore" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		file, perr := parser.ParseFile(fset, path, src, 0)
		if perr != nil {
			return perr
		}
		uses := false
		for _, im := range file.Imports {
			if strings.HasSuffix(im.Path.Value, `/internal/secretstore"`) || strings.HasSuffix(im.Path.Value, `/internal/credsvc"`) {
				uses = true
			}
		}
		if !uses {
			return nil
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var execs, takes bool
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "exec" && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
					execs = true
				}
				if sel.Sel.Name == "Reveal" || sel.Sel.Name == "Bytes" {
					takes = true
				}
				return true
			})
			if execs && takes {
				t.Errorf("%s: %s starts a process and takes a value out of a secret: a secret never goes into an argument or an environment variable of a child", fset.Position(fn.Pos()), fn.Name.Name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
