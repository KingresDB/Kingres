// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package httpapi

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/auth"
)

// A follower's summary is the leader's: the leader accepts the forwarded read. A follower whose leader does not answer says so and answers from its own copy.
func TestClusterSummaryOnAFollowerAsksTheLeader(t *testing.T) {
	fw := &direct{leader: "leader-1"}
	_, follower := twoServers(t, fw)
	get := func() string {
		w := follower.do(req{method: "GET", path: "/api/v1/cluster/summary", bearer: follower.token(auth.RoleAdmin)})
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	if body := get(); strings.Contains(body, "did not answer") || fw.calls != 1 || fw.lastReq.OperationID != "getClusterSummary" {
		t.Errorf("calls %d, op %q: %s", fw.calls, fw.lastReq.OperationID, body)
	}
	fw.target = nil
	if body := get(); !strings.Contains(body, "the manager leader did not answer") {
		t.Errorf("a leader that is gone: %s", body)
	}
}

// Every operation that a server asks the leader for (askLeaderRead) is one that the leader accepts over the forward call: otherwise the follower silently keeps its own
// answer, or calls the leader silent. The names are read from the source: a literal at the call, or at the calls of the function that passes its parameter on.
func TestEveryReadAskedOfTheLeaderIsAcceptedByIt(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var funcs []*ast.FuncDecl
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				funcs = append(funcs, fd)
			}
		}
	}
	calls := func(name string, f func(in *ast.FuncDecl, args []ast.Expr)) {
		for _, fd := range funcs {
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == name {
						f(fd, c.Args)
					}
				}
				return true
			})
		}
	}
	ops := map[string]bool{}
	var collect func(name string, arg int)
	collect = func(name string, arg int) {
		calls(name, func(in *ast.FuncDecl, args []ast.Expr) {
			switch a := args[arg].(type) {
			case *ast.BasicLit:
				op, err := strconv.Unquote(a.Value)
				if err != nil {
					t.Fatal(err)
				}
				ops[op] = true
				return
			case *ast.Ident:
				i := 0
				for _, p := range in.Type.Params.List {
					for _, n := range p.Names {
						if n.Name == a.Name {
							collect(in.Name.Name, i)
							return
						}
						i++
					}
				}
			}
			t.Errorf("%s: the operation passed to %s cannot be read from the source", fset.Position(args[arg].Pos()), name)
		})
	}
	collect("askLeaderRead", 3)
	if len(ops) < 5 {
		t.Fatalf("only %v found", ops)
	}
	for id := range ops {
		op, found := operationByID(id)
		if !found {
			t.Errorf("%s is no operation of the contract", id)
		} else if !forwardsToLeader(op) && !forwardedReads[id] {
			t.Errorf("%s is asked of the leader, which refuses it (leaderBoundReads or forwardedReads)", id)
		}
	}
}
