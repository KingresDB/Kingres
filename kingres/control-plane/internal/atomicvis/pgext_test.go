// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package atomicvis

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/extguard"
)

// sqlConn is a connection that records the statements and answers from canned rows.
type sqlConn struct {
	mu     *sync.Mutex
	log    *[]string
	closed *int
	row    []any   // the row QueryRow scans
	rows   [][]any // the rows Query returns
	d      *sqlDialer
}

type fakeRow struct{ vals []any }

func (r fakeRow) Scan(dest ...any) error {
	if len(dest) != len(r.vals) {
		return errors.New("column count")
	}
	for i, d := range dest {
		assign(d, r.vals[i])
	}
	return nil
}

func assign(dest, v any) {
	switch d := dest.(type) {
	case *string:
		*d = v.(string)
	case *bool:
		*d = v.(bool)
	case *int64:
		*d = v.(int64)
	case **int64:
		if v == nil {
			*d = nil
		} else {
			x := v.(int64)
			*d = &x
		}
	case *map[string]string:
		if v == nil {
			*d = nil
		} else {
			*d = v.(map[string]string)
		}
	case *float64:
		*d = v.(float64)
	default:
		panic("unhandled destination")
	}
}

type fakeRows struct {
	pgx.Rows // the methods the tests do not use
	rows     [][]any
	i        int
}

func (r *fakeRows) Close()                                       {}
func (r *fakeRows) Err() error                                   { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Next() bool                                   { r.i++; return r.i <= len(r.rows) }
func (r *fakeRows) Scan(dest ...any) error                       { return fakeRow{r.rows[r.i-1]}.Scan(dest...) }
func (r *fakeRows) Values() ([]any, error)                       { return r.rows[r.i-1], nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }

func (c *sqlConn) note(sql string, args []any) {
	c.mu.Lock()
	*c.log = append(*c.log, strings.Join(strings.Fields(sql), " ")+" "+jsonOf(args))
	c.mu.Unlock()
}

func jsonOf(v any) string { b, _ := json.Marshal(v); return string(b) }

func (c *sqlConn) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	if sql == sqlCapability {
		// The look-up of the objects is not one of the statements of the seam: it is counted apart and answered from d.have (every object, unless a test removed some).
		c.mu.Lock()
		c.d.capChecks++
		c.mu.Unlock()
		return &fakeRows{rows: c.d.capabilityRows()}, nil
	}
	c.note(sql, args)
	return &fakeRows{rows: c.rows}, nil
}
func (c *sqlConn) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	c.note(sql, args)
	return fakeRow{c.row}
}
func (c *sqlConn) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.note(sql, args)
	return pgconn.CommandTag{}, nil
}
func (c *sqlConn) Close(context.Context) error {
	c.mu.Lock()
	*c.closed++
	c.mu.Unlock()
	return nil
}

type sqlDialer struct {
	mu     sync.Mutex
	log    []string
	closed int
	dials  []string
	row    []any
	rows   [][]any
	// capChecks counts the look-ups of the objects; lacking names objects (as RequiredObjects spells them) the node does not have; wrongShape and noExecute name
	// functions whose result text is another or that the service role may not execute.
	capChecks  int
	lacking    map[string]bool
	wrongShape map[string]bool
	noExecute  map[string]bool
}

// capabilityRows is what the node answers to sqlCapability: one row per required object, as present as the test says.
func (d *sqlDialer) capabilityRows() [][]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	var rows [][]any
	for _, f := range requiredFunctions {
		label := "function " + f.Identity
		shape := f.Result
		if d.wrongShape[label] {
			shape = "TABLE(other text)"
		}
		rows = append(rows, []any{"function", f.Identity, !d.lacking[label], shape, !d.noExecute[label]})
	}
	for _, r := range requiredRelations {
		rows = append(rows, []any{"table", r, !d.lacking["table "+r], "", true})
	}
	return rows
}

func (d *sqlDialer) Dial(_ context.Context, n Node, db string) (Conn, error) {
	d.mu.Lock()
	d.dials = append(d.dials, n.Host+"/"+db)
	d.mu.Unlock()
	return &sqlConn{mu: &d.mu, log: &d.log, closed: &d.closed, row: d.row, rows: d.rows, d: d}, nil
}

var nodeX = Node{ID: 3, GroupID: 1, Host: "h2", Port: 5433, Primary: true}

func newPG(guard func(context.Context, Conn) (extguard.Info, error)) (*PGExt, *sqlDialer) {
	d := &sqlDialer{}
	return &PGExt{Dialer: d, Guard: guard}, d
}

func present(v string) func(context.Context, Conn) (extguard.Info, error) {
	return func(context.Context, Conn) (extguard.Info, error) {
		return extguard.Info{Name: extguard.Shard, Present: v != "", Version: v, Schema: "kingres"}, nil
	}
}

// Every statement is schema-qualified and uses bind parameters only, and the seams document lists the same ones.
func TestStatementsAreQualifiedAndParameterised(t *testing.T) {
	for name, sql := range Statements() {
		if !regexp.MustCompile(`kingres\.av_[a-z_]+\(`).MatchString(sql) {
			t.Errorf("%s: %s", name, sql)
		}
		// Whatever follows FROM or SELECT is a call of a function of the schema kingres: no unqualified call, and no value in the text.
		if regexp.MustCompile(`'[^']*'`).MatchString(sql) {
			t.Errorf("%s has a literal: %s", name, sql)
		}
		for _, m := range regexp.MustCompile(`([a-z_.]+)\(`).FindAllStringSubmatch(sql, -1) {
			if !strings.HasPrefix(m[1], "kingres.av_") {
				t.Errorf("%s calls %s", name, m[1])
			}
		}
	}
	if len(Statements()) != 8 {
		t.Fatal("one statement per method of Ext")
	}
}

// Each write is one statement with the arguments in order, on the database it names (the instance-level ones on the instance database), and the connection is closed.
func TestPGExtWritesRunTheSeamStatements(t *testing.T) {
	p, d := newPG(present("0.11"))
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.SetMode(ctx, nodeX, "shop", ModeEnforce, ScopeStatements))
	must(p.SetWindowAction(ctx, nodeX, ActionRollback))
	must(p.SetKill(ctx, nodeX, true))
	must(p.SetGroupReady(ctx, nodeX, "shop", false, "promoted"))
	must(p.PushCluster(ctx, nodeX, "shop", ClusterState{Ready: true, SettingsHash: "abc", CatalogVersion: 9, Note: "n"}))
	want := []string{
		`SELECT kingres.av_set_mode($1::text, $2::text) ["enforce","statements"]`,
		`SELECT kingres.av_set_window_action($1::text) ["rollback"]`,
		`SELECT kingres.av_set_kill($1::boolean) [true]`,
		`SELECT kingres.av_set_ready($1::boolean, $2::text) [false,"promoted"]`,
		`SELECT kingres.av_push_cluster($1::boolean, $2::text, $3::bigint, $4::text) [true,"abc",9,"n"]`,
	}
	if strings.Join(d.log, "\n") != strings.Join(want, "\n") {
		t.Fatalf("statements:\n%s", strings.Join(d.log, "\n"))
	}
	if d.closed != 5 {
		t.Fatalf("%d connections closed of 5", d.closed)
	}
	wantDB := []string{"h2/shop", "h2/kingres_system", "h2/kingres_system", "h2/shop", "h2/shop"}
	if strings.Join(d.dials, ",") != strings.Join(wantDB, ",") {
		t.Fatalf("databases: %v", d.dials)
	}
}

// The extension schema is checked before anything is called: an untrusted schema (a database owner made objects in it) stops every method, with no statement sent.
func TestPGExtCallsNothingWhenTheSchemaIsNotTrusted(t *testing.T) {
	untrusted := func(context.Context, Conn) (extguard.Info, error) {
		return extguard.Info{}, &extguard.UntrustedError{Extension: extguard.Shard, Schema: "kingres", Reason: extguard.ReasonForeignObject, Detail: "function kingres.av_node_status()"}
	}
	p, d := newPG(untrusted)
	ctx := context.Background()
	errs := []error{}
	_, e := p.Status(ctx, nodeX, "shop")
	errs = append(errs, e)
	_, e = p.Metrics(ctx, nodeX, "shop")
	errs = append(errs, e)
	_, e = p.Prepared(ctx, nodeX, "shop", time.Second)
	errs = append(errs, e)
	errs = append(errs, p.SetMode(ctx, nodeX, "shop", ModeRecord, ScopeAutocommit), p.SetWindowAction(ctx, nodeX, ActionCount), p.SetKill(ctx, nodeX, false),
		p.SetGroupReady(ctx, nodeX, "shop", true, ""), p.PushCluster(ctx, nodeX, "shop", ClusterState{}))
	for i, e := range errs {
		if _, bad := extguard.IsUntrusted(e); !bad {
			t.Errorf("method %d: %v", i, e)
		}
	}
	if len(d.log) != 0 {
		t.Fatalf("statements were sent to a node whose schema is not trusted: %v", d.log)
	}
	if d.closed != len(errs) {
		t.Fatalf("%d of %d connections closed", d.closed, len(errs))
	}
}

// An absent extension is not an error of Status: the list of what is missing is reported and no call goes into the schema; every other method refuses with
// ErrUnsupported. No look-up of the objects is made without an extension.
func TestPGExtAbsentExtension(t *testing.T) {
	p, d := newPG(present(""))
	ctx := context.Background()
	st, err := p.Status(ctx, nodeX, "shop")
	if err != nil || st.Mode != "" || len(st.Missing) != 1 || st.Missing[0] != extensionAbsent {
		t.Fatalf("%+v %v", st, err)
	}
	for i, e := range []error{p.SetMode(ctx, nodeX, "shop", ModeRecord, ScopeAutocommit), p.PushCluster(ctx, nodeX, "shop", ClusterState{}), p.SetKill(ctx, nodeX, true)} {
		if !errors.Is(e, ErrUnsupported) {
			t.Errorf("method %d: %v", i, e)
		}
	}
	if _, e := p.Metrics(ctx, nodeX, "shop"); !errors.Is(e, ErrUnsupported) {
		t.Errorf("metrics: %v", e)
	}
	if len(d.log) != 0 || d.capChecks != 0 {
		t.Fatalf("statements were sent: %v (%d look-ups)", d.log, d.capChecks)
	}
}

// The gate is the objects, never the version: an extension at any version text is capable when every object is there, and an extension at the very version the
// design once named is not when one is missing (owner decision R-INT-1).
func TestPGExtGateIsTheObjectsNotTheVersion(t *testing.T) {
	for _, ver := range []string{"0.10", "0.11", "0.12", "7.3.1", "next"} {
		p, d := newPG(present(ver))
		d.row = []any{ver, "off", "autocommit", false, false, "count", int64(1000), int64(500), int64(60000), "h", false, int64(0), "", false, "", int64(0), false, false, nil, nil, int64(0), nil, int64(0)}
		st, err := p.Status(context.Background(), nodeX, "shop")
		if err != nil || len(st.Missing) != 0 || st.Version != ver || st.Mode != ModeOff {
			t.Fatalf("version %q with every object is capable: %+v %v", ver, st, err)
		}
		if err := p.SetKill(context.Background(), nodeX, true); err != nil {
			t.Fatalf("version %q: %v", ver, err)
		}
	}
	p, d := newPG(present("0.11"))
	d.lacking = map[string]bool{"function kingres.av_set_kill(boolean)": true}
	if err := p.SetKill(context.Background(), nodeX, true); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("version 0.11 without one function: %v", err)
	}
}

// Every object of the list, taken away alone, makes the node not capable: Status names it, no method calls into the schema, and every connection is closed. A
// function whose columns differ, or that the service role may not execute, counts as missing. This is the test that a check which accepts a node lacking one object fails.
func TestPGExtEveryRequiredObjectCounts(t *testing.T) {
	ctx := context.Background()
	for _, obj := range RequiredObjects() {
		for _, how := range []string{"lacking", "wrongShape", "noExecute"} {
			if how != "lacking" && !strings.HasPrefix(obj, "function ") {
				continue
			}
			if how == "wrongShape" && !strings.Contains(obj, "av_node_status") && !strings.Contains(obj, "av_metrics") && !strings.Contains(obj, "av_prepared") {
				continue
			}
			p, d := newPG(present("0.11"))
			m := map[string]bool{obj: true}
			switch how {
			case "lacking":
				d.lacking = m
			case "wrongShape":
				d.wrongShape = m
			default:
				d.noExecute = m
			}
			st, err := p.Status(ctx, nodeX, "shop")
			if err != nil || len(st.Missing) != 1 || !strings.HasPrefix(st.Missing[0], obj) || st.Mode != "" {
				t.Fatalf("%s (%s): %+v %v", obj, how, st, err)
			}
			if _, err := p.Metrics(ctx, nodeX, "shop"); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("%s (%s): metrics %v", obj, how, err)
			}
			var me *MissingObjectsError
			if err := p.SetMode(ctx, nodeX, "shop", ModeRecord, ScopeAutocommit); !errors.As(err, &me) || len(me.Missing) != 1 || !strings.Contains(me.Error(), obj) {
				t.Fatalf("%s (%s): setMode %v", obj, how, err)
			}
			if len(d.log) != 0 {
				t.Fatalf("%s (%s): the schema was called: %v", obj, how, d.log)
			}
			if d.closed != 3 {
				t.Fatalf("%s (%s): %d connections closed of 3", obj, how, d.closed)
			}
		}
	}
}

// The look-up is one statement per call, before the call, with the two arrays of names as its only arguments; it names nothing of the user and sends no literal.
func TestPGExtLooksUpTheObjectsOnceBeforeEachCall(t *testing.T) {
	p, d := newPG(present("0.11"))
	ctx := context.Background()
	if err := p.SetKill(ctx, nodeX, true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Metrics(ctx, nodeX, "shop"); err != nil {
		t.Fatal(err)
	}
	if d.capChecks != 2 || len(d.log) != 2 {
		t.Fatalf("%d look-ups for two calls: %v", d.capChecks, d.log)
	}
	if strings.Contains(sqlCapability, "kingres.av_") || !strings.Contains(sqlCapability, "to_regprocedure") || !strings.Contains(sqlCapability, "to_regclass") {
		t.Fatal("the look-up reads the catalogues and calls nothing of the schema")
	}
}

// The columns of av_node_status are read in the order of the contract, with the optional ages null.
func TestPGExtReadsTheStatusRow(t *testing.T) {
	p, d := newPG(present("0.11"))
	d.row = []any{"0.11", "enforce", "statements", true, false, "rollback", int64(1000), int64(500), int64(60000), "hash1",
		true, int64(63000), "", true, "hash1", int64(9),
		false, true, nil, int64(5000), int64(12), nil, int64(2)}
	st, err := p.Status(context.Background(), nodeX, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "0.11" || st.Mode != ModeEnforce || st.Scope != ScopeStatements || !st.Recording || st.Kill || st.Action != ActionRollback || st.DtxWindow != time.Second || st.SettingsHash != "hash1" ||
		!st.GroupReady || st.ReadyAge != 63*time.Second || !st.ClusterReady || st.ExpectedHash != "hash1" || st.CatalogVersion != 9 || st.Young || !st.ClockAnomaly ||
		st.LastOverrunAge != nil || st.OldestPreparedAge == nil || *st.OldestPreparedAge != 5*time.Second || st.MemberRows != 12 || st.DecidedPendingAge != nil || st.IncidentRows != 2 {
		t.Fatalf("%+v", st)
	}
	if !strings.Contains(d.log[0], "FROM kingres.av_node_status()") {
		t.Fatal(d.log)
	}
}

func TestPGExtReadsMetricsAndPrepared(t *testing.T) {
	p, d := newPG(present("0.11"))
	d.rows = [][]any{{"av_validations_total", map[string]string{"result": "ok"}, float64(7)}}
	rows, err := p.Metrics(context.Background(), nodeX, "shop")
	if err != nil || len(rows) != 1 || rows[0].Name != "av_validations_total" || rows[0].Labels["result"] != "ok" || rows[0].Value != 7 {
		t.Fatalf("%+v %v", rows, err)
	}
	d.rows = [][]any{{"kingres_h0_1_2_3_p0.1_n3_aa", int64(61000)}}
	tx, err := p.Prepared(context.Background(), nodeX, "shop", time.Minute)
	if err != nil || len(tx) != 1 || tx[0].Age != 61*time.Second || tx[0].GID == "" {
		t.Fatalf("%+v %v", tx, err)
	}
	if !strings.HasSuffix(d.log[1], "[60000]") {
		t.Fatalf("the minimum age is in milliseconds: %v", d.log)
	}
}

// --- the transport --------------------------------------------------------------------------------------------------------------------------------

// Through the internal call, every method of Ext reaches the Ext of the server that runs the node, with the same arguments and the same answers; a node of this
// server is not called through the network.
func TestRemoteAndAgentRoundTrip(t *testing.T) {
	back := NewFake(ThreeGroups()...)
	remoteCalls := 0
	agents := map[string]*Agent{}
	for _, h := range []string{"h1", "h2", "h3"} {
		agents[h] = &Agent{Ext: back, Self: h}
	}
	r := &Remote{Self: "h1", Local: back, Call: func(ctx context.Context, server, method, path string, in, out any) error {
		remoteCalls++
		if method != "POST" || path != CallPath {
			t.Errorf("%s %s", method, path)
		}
		body, _ := json.Marshal(in)
		res, err := agents[server].Handle(ctx, body)
		if err != nil {
			return err
		}
		b, _ := json.Marshal(res)
		return json.Unmarshal(b, out)
	}}
	ctx := context.Background()
	n3 := Node{ID: 3, GroupID: 1, Host: "h2", Port: 5433, Primary: true}
	if err := r.SetMode(ctx, n3, "shop", ModeRecord, ScopeAutocommit); err != nil {
		t.Fatal(err)
	}
	if err := r.SetWindowAction(ctx, n3, ActionRollback); err != nil {
		t.Fatal(err)
	}
	if err := r.SetKill(ctx, n3, true); err != nil {
		t.Fatal(err)
	}
	if err := r.SetGroupReady(ctx, n3, "shop", true, "x"); err != nil {
		t.Fatal(err)
	}
	if err := r.PushCluster(ctx, n3, "shop", ClusterState{Ready: true, SettingsHash: "h", CatalogVersion: 4}); err != nil {
		t.Fatal(err)
	}
	st, err := r.Status(ctx, n3, "shop")
	if err != nil || st.Mode != ModeRecord || st.Action != ActionRollback || !st.Kill || !st.GroupReady || st.CatalogVersion != 4 || st.ExpectedHash != "h" {
		t.Fatalf("%+v %v", st, err)
	}
	back.With(3, func(n *FakeNode) {
		n.Rows["shop"] = []MetricRow{row(MetricValidations, 3, "result", "ok")}
		n.Prepared = []PreparedTx{{GID: "g", Age: 9 * time.Second}, {GID: "young", Age: time.Second}}
		v := 2 * time.Second
		n.LastOverrun = &v
	})
	if m, err := r.Metrics(ctx, n3, "shop"); err != nil || len(m) != 1 || m[0].Labels["result"] != "ok" {
		t.Fatalf("%+v %v", m, err)
	}
	if p, err := r.Prepared(ctx, n3, "shop", 5*time.Second); err != nil || len(p) != 1 || p[0].GID != "g" {
		t.Fatalf("%+v %v", p, err)
	}
	if st, _ := r.Status(ctx, n3, "shop"); st.LastOverrunAge == nil || *st.LastOverrunAge != 2*time.Second || st.OldestPreparedAge == nil {
		t.Fatalf("durations did not survive the transport: %+v", st)
	}
	if remoteCalls != 9 {
		t.Fatalf("%d remote calls", remoteCalls)
	}
	// A node of this server goes straight to Local.
	n1 := Node{ID: 1, GroupID: 0, Host: "h1", Port: 5432, Primary: true}
	if _, err := r.Status(ctx, n1, "shop"); err != nil || remoteCalls != 9 {
		t.Fatalf("a local node was called through the network (%d)", remoteCalls)
	}
	// An error of the node comes back as an error.
	back.With(3, func(n *FakeNode) { n.Reachable = false })
	if _, err := r.Status(ctx, n3, "shop"); err == nil {
		t.Fatal("the failure of the node was lost")
	}
}

// The call is a closed set of operations and only about the nodes of the server that answers; a body that is not valid is refused and nothing is run.
func TestAgentRefusesWhatIsNotInTheSet(t *testing.T) {
	back := NewFake(ThreeGroups()...)
	a := &Agent{Ext: back, Self: "h2"}
	ctx := context.Background()
	for name, body := range map[string]string{
		"not json":       `{`,
		"unknown op":     `{"op":"dropEverything","node":{"ID":3,"Host":"h2"}}`,
		"another server": `{"op":"setKill","node":{"ID":1,"Host":"h1"},"on":true}`,
		"invalid mode":   `{"op":"setMode","node":{"ID":3,"Host":"h2"},"database":"shop","mode":"yes","scope":"autocommit"}`,
		"invalid action": `{"op":"setWindowAction","node":{"ID":3,"Host":"h2"},"action":"explode"}`,
		"empty":          `{}`,
	} {
		if _, err := a.Handle(ctx, []byte(body)); !errors.Is(err, ErrBadCall) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(back.Calls()) != 0 {
		t.Fatalf("a refused call ran: %v", back.Calls())
	}
}
