// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026 RooyeKhat Media Co

package ops

import (
	"reflect"
	"strings"
	"testing"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cluster"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extregistry"
)

func TestSplitLibraries(t *testing.T) {
	cases := map[string][]string{
		"":                                      nil,
		"a":                                     {"a"},
		"kingres_shard, kingres_ledger,pgaudit": {"kingres_shard", "kingres_ledger", "pgaudit"},
		`"pg_stat_statements",pg_cron.so`:       {"pg_stat_statements", "pg_cron"},
		" , a ,, b ":                            {"a", "b"},
	}
	for in, want := range cases {
		if got := splitLibraries(in); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

func TestDependentKind(t *testing.T) {
	cases := map[string]string{
		"index docs_trgm": "index", "view kvv": "view", "materialized view mv": "view", "function f(integer)": "function", "trigger t on table x": "trigger",
		"type hstore_x": "type", "default value for column c of table t": "default", "rule _RETURN on view v": "view", "constraint c on table t": "table",
		"table kv": "table", "table kv column h": "column", "column h of table kv": "column", "column h of view kvv": "column", "something else": "table",
	}
	for in, want := range cases {
		if got := dependentKind(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

// The query that reads the digests of the files names only paths of the extensions directory, below the directory of the installation.
func TestDigestSQL(t *testing.T) {
	q, err := digestSQL([]string{"$extdir/a/a.so", "$extdir/b.control"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"PKGLIBDIR", "SHAREDIR", "!=", "/extension/b.control", "/a.so", "jsonb_build_object('$extdir/a/a.so'", "'$extdir/b.control'", "'/extensions/a/a.so'", "'/extensions/b.control'", "pg_config", "BINDIR", "sha256(", "pg_stat_file("} {
		if !strings.Contains(q, want) {
			t.Errorf("the query lacks %s: %s", want, q)
		}
	}
	if q, err := digestSQL(nil); q != "" || err != nil {
		t.Errorf("no paths: %q %v", q, err)
	}
	for _, bad := range []string{"/etc/passwd", "$extdir/../x", "$extdir/x'; drop", "$extdir/", "$libdir/x.so", "$extdir/a b", "$extdir/a\\b", "$extdir/a\"b"} {
		if _, err := digestSQL([]string{bad}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestMajorOf(t *testing.T) {
	st := []extServerState{{Reachable: true, Major: 19}, {Reachable: false, Major: 5}, {Reachable: true, Major: 18}}
	if got := majorOf(st); got != 18 {
		t.Errorf("the smallest major of the reachable servers: %d", got)
	}
	if majorOf(nil) != 0 || majorOf([]extServerState{{Major: 18}}) != 0 {
		t.Error("no reachable server, no major")
	}
}

func TestFeatureQueriesCoverEveryFeature(t *testing.T) {
	for _, f := range extregistry.Features {
		q, ok := featureQueries[f]
		if !ok || q.sql == "" {
			t.Errorf("feature %s has no query", f)
		}
	}
	if len(featureQueries) != len(extregistry.Features) {
		t.Error("a query for a feature that does not exist")
	}
}

func TestCheckResultsCollectEveryServer(t *testing.T) {
	var c checkResults
	if c.err() != nil {
		t.Fatal("no failure, no error")
	}
	c.record("a", nil)
	c.record("b", extErr("x_code", "first"))
	c.record("c", extErr("y_code", "second"))
	err := c.err()
	ee, ok := err.(*extError)
	if !ok || ee.code != "x_code" || !strings.Contains(ee.msg, "first") || !strings.Contains(ee.msg, "second") || !strings.Contains(ee.msg, "server b") || !strings.Contains(ee.msg, "server c") {
		t.Fatalf("%v", err)
	}
	var d checkResults
	d.record("a", errPlain("boom"))
	if d.err() == nil || d.err().Error() != "boom" {
		t.Fatalf("%v", d.err())
	}
}

type errPlain string

func (e errPlain) Error() string { return string(e) }

func TestInstanceByPort(t *testing.T) {
	list := []cluster.LocalInstance{{ID: 1, Port: 5432}, {ID: 102, Port: 5700}}
	if id, err := instanceByPort(list, 5700); err != nil || id != 102 {
		t.Fatalf("%d %v", id, err)
	}
	if id, err := instanceByPort(list, 5432); err != nil || id != 1 {
		t.Fatalf("%d %v", id, err)
	}
	if _, err := instanceByPort(list, 6000); err == nil || !strings.Contains(err.Error(), "6000") {
		t.Fatalf("%v", err)
	}
	if _, err := instanceByPort(nil, 5432); err == nil {
		t.Fatal("no instance, no answer")
	}
}
