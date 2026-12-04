// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package failover

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The kinds of the HA loop are written once (HACriticalKinds). A task kind that is added with "failover" or "switchover" in
// its name, or as a Kind constant of this package, must be in the list, or an orphan of it waits behind the long tasks of the
// other loop.
func TestHACriticalKindsHoldEveryFailoverKind(t *testing.T) {
	in := map[string]bool{}
	for _, k := range HACriticalKinds {
		in[k] = true
	}
	for _, k := range []string{KindFailover, KindRestore} {
		if !in[k] {
			t.Errorf("%q is not in HACriticalKinds", k)
		}
	}
	// Names of the same shape that are not task kinds (a setting).
	// transfer.failoverslots.apply (phase 24) is about slots that follow a failover, not a failover: it gives way and is in no exclusion, so it must NOT be HA
	// critical (it would then be claimed ahead of the long tasks); its step id has the same shape.
	notKinds := map[string]bool{"rebalance.automatic.failoverSettleSeconds": true, "transfer.failoverslots.apply": true, "failoverslots.apply": true}
	kindShape := regexp.MustCompile(`^[a-z]+(\.[A-Za-z]+)+$`)
	fset := token.NewFileSet()
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			return perr
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			v, uerr := strconv.Unquote(lit.Value)
			low := strings.ToLower(v)
			if uerr == nil && kindShape.MatchString(v) && (strings.Contains(low, "failover") || strings.Contains(low, "switchover")) && !in[v] && !notKinds[v] {
				t.Errorf("%s: the task kind %q is not in HACriticalKinds", fset.Position(lit.Pos()), v)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Every Kind constant of this package is HA critical.
	pf, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool { return !strings.HasSuffix(fi.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pf {
		for _, f := range pkg.Files {
			for _, d := range f.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.CONST {
					continue
				}
				for _, sp := range gd.Specs {
					vs := sp.(*ast.ValueSpec)
					for i, nm := range vs.Names {
						if !strings.HasPrefix(nm.Name, "Kind") || i >= len(vs.Values) {
							continue
						}
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok {
							if v, _ := strconv.Unquote(lit.Value); !in[v] {
								t.Errorf("%s (%q) is a task kind of the failover package and is not in HACriticalKinds", nm.Name, v)
							}
						}
					}
				}
			}
		}
	}
}
