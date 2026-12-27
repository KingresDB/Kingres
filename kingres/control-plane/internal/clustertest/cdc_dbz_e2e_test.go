// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// The permanent mirror of a source of the Debezium kinds end to end (phase 25): a cluster of three servers, a source database in a container, the runner of the kingres-cdc
// package behind a socket that the trial's script provides (KINGRES_TEST_CDC_SOCKET), and one mirror with a distributed, a reference and two local tables, driven only through the
// REST operations. The life that is shown: preflight, snapshot with changes during it, stream, a truncate that blocks the table (where the source can truncate), the level
// refused while a writer runs, the cutover with checksums, the finish, the identity above the source's and the target equal to the source.
//
// One body serves every kind. A kind is a dbzEngine: how to run SQL at its source, its schema, and the few statements that differ in dialect (the tests of the kinds are in
// cdc_mysql_e2e_test.go for MySQL and MariaDB and in cdc_dbz_kinds_test.go for the others).
type dbzEngine struct {
	name, kind string
	host       string
	port       int
	database   string // databaseName of the source record
	container  string // "container" of the source record (the Oracle PDB)
	user, pass string
	ca         []byte
	ackIDs     []string // the ids of the acknowledge items of the preflight that the trial gives (anything else that asks for one fails the trial)
	schema     string   // the schema (database) of the source tables
	tn         func(logical string) string
	// run runs a batch as the administrator of the source and returns its output.
	run func(sql string) (string, error)
	// ddl creates the schema and the four tables (orders, refs, notes, items) and switches capture on where the kind needs it; afterDDL waits for a capture that needs time.
	ddl      []string
	afterDDL func(t *testing.T)
	// seed fills the tables before the mirror starts; live1 and live2 run while the snapshot and the stream run.
	seed, live1, live2 []string
	insertNote         func(id int, body string) string
	truncate           string // "": the kind cannot truncate a captured table (SQL Server refuses it, Db2 does not see it)
	truncateRefused    bool   // the source must refuse the truncate (SQL Server)
	liveItems          string
	itemCount, itemMax string
	// the text of a column in the one canonical line per row: kind "i" (integer, not null), "s" (text), "d" (decimal), "t" (timestamp with microseconds)
	col    func(kind, name string) string
	concat func(parts []string) string
	// quiet: the kind cannot prove the level, the cutover uses the quiet window (and says so in its plan)
	quiet bool
	// checkDefaults, when set, looks at the column defaults after the finish: the plan and the row that the trial inserted without them (issue 121)
	checkDefaults func(t *testing.T, plan map[string]any, chk *pgx.Conn, newID int64)
	// afterStream: the live changes wait until the mirror streams (SQL Server: a change committed but not yet captured when the snapshot starts shows in the snapshot and again in the stream, which the connector leaves to the consumer)
	afterStream bool
	// mirrorOptions are the options of the mirror (Db2: the heartbeat table and its interval, P25-19); heartbeatRefusals are mirrors whose preflight must refuse (a heartbeat table the source cannot use): the table and the code of the refusal that the report must carry
	mirrorOptions     map[string]any
	heartbeatRefusals [][2]string
}

// tcol is a target column in a statement: every engine's columns are lower case on the target (Oracle and Db2 upper case names are folded, owner decision of 2026-12-14).
func (e *dbzEngine) tcol(c string) string { return c }

var dbzColumns = map[string][][2]string{
	"orders": {{"i", "id"}, {"i", "tenant"}, {"s", "v"}, {"d", "amount"}, {"t", "born"}},
	"refs":   {{"i", "id"}, {"s", "v"}},
	"notes":  {{"i", "id"}, {"s", "body"}},
}

// rowsSQL is the statement that gives one canonical line per row of a table at the source.
func (e *dbzEngine) rowsSQL(table string) string {
	var parts []string
	for _, c := range dbzColumns[table] {
		parts = append(parts, e.col(c[0], c[1]))
	}
	return "SELECT " + e.concat(parts) + " FROM " + e.schema + "." + e.tn(table) + " ORDER BY id;"
}

func digestLines(lines []string) string {
	h := md5.Sum([]byte(strings.Join(lines, "\n")))
	return strconv.Itoa(len(lines)) + ":" + hex.EncodeToString(h[:])
}

func splitLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimRight(l, "\r "); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// targetLines are the same lines read from the target.
// targetSQL is the statement that gives the same lines from the target. The table names are folded to lower case by the mirror (nameCase), the column names of an Oracle or Db2 source are folded the same way
// (an all upper case name becomes lower case).
func (e *dbzEngine) targetSQL(table string) string {
	q := func(c string) string { return c }
	var parts []string
	for _, c := range dbzColumns[table] {
		x := q(c[1])
		switch c[0] {
		case "d":
			x = "coalesce(" + x + "::text,'~')"
		case "t":
			x = "coalesce(to_char(" + x + ",'YYYY-MM-DD HH24:MI:SS.US'),'~')"
		case "s":
			x = "coalesce(" + x + ",'~')"
		}
		parts = append(parts, x)
	}
	return "select " + strings.Join(parts, "||'|'||") + " from src." + table + " order by " + q("id")
}

// defaultsCheck is the look at the column defaults and the NULLs of the items table (issue 121): the plan carries exactly the columns of carried and lists those of listed,
// the row that was inserted without them satisfies rowOK, and the NULLs that the source wrote to state (a column with a default) in the snapshot (snap-null), in a streamed
// insert (live-null) and in a streamed update (live) are NULL on the target.
func defaultsCheck(carried, listed []string, rowOK string) func(*testing.T, map[string]any, *pgx.Conn, int64) {
	return func(t *testing.T, plan map[string]any, chk *pgx.Conn, newID int64) {
		t.Helper()
		ctx := context.Background()
		var have []string
		ds, _ := plan["columnDefaults"].([]any)
		for _, d := range ds {
			if m, ok := d.(map[string]any); ok {
				have = append(have, fmt.Sprint(m["column"]))
			}
		}
		sort.Strings(have)
		if strings.Join(have, ",") != strings.Join(carried, ",") {
			t.Errorf("the defaults of the plan are %v, want %v: %v", have, carried, plan["columnDefaults"])
		}
		for _, c := range listed {
			if nc := fmt.Sprint(plan["notCarried"]); !strings.Contains(nc, "default of column "+c+" (") && !strings.Contains(nc, "default of column "+c+":") {
				t.Errorf("notCarried lacks the default of %s: %v", c, plan["notCarried"])
			}
		}
		var ok bool
		if err := chk.QueryRow(ctx, "SELECT "+rowOK+" FROM src.items WHERE id = $1", newID).Scan(&ok); err != nil || !ok {
			var row string
			_ = chk.QueryRow(ctx, "SELECT i::text FROM src.items i WHERE id = $1", newID).Scan(&row)
			t.Errorf("the row that relies on the defaults: %v %v: %s", ok, err, row)
		}
		var nulls string
		if err := chk.QueryRow(ctx, "SELECT string_agg(label, ',' ORDER BY label COLLATE \"C\") FROM src.items WHERE state IS NULL").Scan(&nulls); err != nil || nulls != "live,live-null,snap-null" {
			t.Errorf("the rows whose state is NULL: %q %v", nulls, err)
		} else {
			t.Logf("defaults and NULLs as wanted: carried %v, listed %v, NULL rows %s", have, listed, nulls)
		}
	}
}

func runDbzMirrorE2E(t *testing.T, e *dbzEngine) {
	t.Setenv("KINGRES_TEST_LIVE_ALLOW_LOOPBACK", "1")
	t.Setenv("KINGRES_CDC_SOCKET", os.Getenv("KINGRES_TEST_CDC_SOCKET"))
	my := func(sql string) string {
		t.Helper()
		out, err := e.run(sql)
		if err != nil {
			t.Fatalf("%s: %s: %v\n%s", e.name, sql, err, out)
		}
		return out
	}
	for _, s := range e.ddl {
		my(s)
	}
	if e.afterDDL != nil {
		e.afterDDL(t)
	}
	for _, s := range e.seed {
		my(s)
	}

	ctx := context.Background()
	c := clustertest.FormTLS(t, 3, nil, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "mdb", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	for _, n := range c.Nodes {
		n.Login(clustertest.AdminUser, clustertest.AdminPass)
	}
	leader.Expect(200, "PATCH", "/settings/cluster", map[string]any{"cdc": map[string]any{"enabled": true, "heartbeatSeconds": 10}})
	src := map[string]any{"name": "src" + e.kind, "kind": e.kind, "host": e.host, "port": e.port, "databaseName": e.database,
		"userName": e.user, "sslmode": "verify-full", "password": e.pass, "rootCertificate": string(e.ca)}
	if e.container != "" {
		src["container"] = e.container
	}
	made := leader.Expect(201, "POST", "/cdc/sources", src)
	srcID := int64(made["sourceId"].(float64))
	table := func(logical, kind string, dist map[string]any) map[string]any {
		m := map[string]any{"sourceSchema": e.schema, "sourceTable": e.tn(logical), "kind": kind}
		if dist != nil {
			m["distribution"] = dist
		}
		return m
	}
	mir := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": "m1", "sourceId": srcID, "databaseName": "mdb", "options": e.mirrorOptions, "tables": []map[string]any{
		table("orders", "distributed", map[string]any{"distributionColumn": e.rawCol("id")}),
		table("refs", "reference", nil),
		table("notes", "local", nil),
		table("items", "local", nil),
	}})
	mid := int64(mir["mirrorId"].(float64))
	mpath := fmt.Sprintf("/cdc/mirrors/%d", mid)
	// a heartbeat table the source cannot use is refused by the preflight, with the statements the administrator must run (P25-19)
	for i, hr := range e.heartbeatRefusals {
		opts := map[string]any{}
		for k, v := range e.mirrorOptions {
			opts[k] = v
		}
		opts["heartbeatTable"] = hr[0]
		neg := leader.Expect(201, "POST", "/cdc/mirrors", map[string]any{"name": fmt.Sprintf("hbneg%d", i), "sourceId": srcID, "databaseName": "mdb", "options": opts,
			"tables": []map[string]any{table("refs", "reference", nil)}})
		np := fmt.Sprintf("/cdc/mirrors/%d", int64(neg["mirrorId"].(float64)))
		if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", np+"/preflight", nil)), 3*time.Minute); res["state"] != "done" {
			t.Fatalf("preflight of the refusal %s: %v\n%s", hr[0], res["error"], leader.LogTail(60))
		}
		rep, _ := leader.Expect(200, "GET", np, nil)["preflight"].(map[string]any)
		found := false
		its, _ := rep["items"].([]any)
		for _, x := range its {
			if it, _ := x.(map[string]any); it["id"] == hr[1] && it["severity"] == "blocker" && it["subject"] == hr[0] && strings.Contains(fmt.Sprint(it["text"]), "ASNCDC.ADDTABLE") {
				found = true
				t.Logf("refusal of %s: %v", hr[0], it["text"])
			}
		}
		if !found {
			t.Fatalf("the preflight of the heartbeat table %s has no blocker %s with the statements to run: %v", hr[0], hr[1], its)
		}
		if res := leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "DELETE", np, nil)), 3*time.Minute); res["state"] != "done" {
			t.Fatalf("the refused mirror is not removed: %v", res["error"])
		}
	}
	failTask := func(what string, res map[string]any) {
		t.Helper()
		if res["state"] != "done" {
			t.Fatalf("%s: %v\n%s", what, res["error"], leader.LogTail(80))
		}
	}
	failTask("preflight", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/preflight", nil)), 3*time.Minute))
	got := leader.Expect(200, "GET", mpath, nil)
	pf, _ := got["preflight"].(map[string]any)
	t.Logf("preflight: state %v (%v) items %v", got["state"], got["stateDetail"], pf["items"])
	if got["state"] != "ready" || pf == nil {
		t.Fatalf("after the preflight the mirror is %v (%v), report %v", got["state"], got["stateDetail"], got["preflight"])
	}
	var acks []string
	items, _ := pf["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		if m["severity"] != "acknowledge" {
			continue
		}
		id, subject := fmt.Sprint(m["id"]), fmt.Sprint(m["subject"])
		if subject == "<nil>" {
			subject = ""
		}
		code := id
		if subject != "" && !strings.Contains(id, ":") {
			code = id + ":" + subject
		}
		known := false
		for _, k := range e.ackIDs {
			// an entry that starts with a colon names the end of an id
			known = known || k == id || (strings.HasPrefix(k, ":") && strings.HasSuffix(id, k))
		}
		if !known {
			t.Fatalf("the preflight asks for an acknowledgement that the trial does not give: %v", m)
		}
		acks = append(acks, code)
	}
	digest, _ := pf["digest"].(string)
	failTask("start", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/start", map[string]any{"preflightDigest": digest, "acknowledge": acks})), 8*time.Minute))

	if e.afterStream {
		for end := time.Now().Add(6 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			if m := leader.Expect(200, "GET", mpath, nil); m["state"] == "streaming" {
				break
			}
		}
	}
	// changes while the snapshot and the stream run
	for _, s := range e.live1 {
		my(s)
	}
	for _, s := range e.live2 {
		my(s)
	}

	srcState := func() string {
		var out []string
		for _, tb := range []string{"orders", "refs", "notes"} {
			out = append(out, digestLines(splitLines(my(e.rowsSQL(tb)))))
		}
		return strings.Join(out, "\n")
	}
	finished := false
	tgtLines := func() map[string][]string {
		chk := leader.ServicePG("mdb")
		if finished { // after the finish the tables belong to the administrator and the service role has no rights on them
			chk.Close(ctx)
			chk = leader.MustPG(clustertest.AdminUser, clustertest.AdminPass, "mdb")
		}
		defer chk.Close(ctx)
		out := map[string][]string{}
		for _, tb := range []string{"orders", "refs", "notes"} {
			rows, err := chk.Query(ctx, e.targetSQL(tb))
			if err != nil {
				out[tb] = []string{"error: " + err.Error()}
				continue
			}
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					out[tb] = append(out[tb], "error: "+err.Error())
					break
				}
				out[tb] = append(out[tb], s)
			}
			rows.Close()
		}
		return out
	}
	tgtState := func() string {
		l := tgtLines()
		var out []string
		for _, tb := range []string{"orders", "refs", "notes"} {
			out = append(out, digestLines(l[tb]))
		}
		return strings.Join(out, "\n")
	}
	// firstDiff names the first line where the source and the target differ, for the failure text
	firstDiff := func() string {
		l := tgtLines()
		var b strings.Builder
		for _, tb := range []string{"orders", "refs", "notes"} {
			s := splitLines(my(e.rowsSQL(tb)))
			for i := 0; i < len(s) || i < len(l[tb]); i++ {
				var a, c string
				if i < len(s) {
					a = s[i]
				}
				if i < len(l[tb]) {
					c = l[tb][i]
				}
				if a != c {
					fmt.Fprintf(&b, "%s line %d: source %q target %q\n", tb, i, a, c)
					break
				}
			}
		}
		return b.String()
	}
	waitEqual := func(what string, d time.Duration) {
		t.Helper()
		want := srcState()
		var have string
		deadline := time.Now().Add(d)
		for time.Now().Before(deadline) {
			if have = tgtState(); have == want {
				return
			}
			time.Sleep(2 * time.Second)
		}
		m := leader.Expect(200, "GET", mpath, nil)
		tabs := leader.Expect(200, "GET", mpath+"/tables", nil)
		ev := leader.Expect(200, "GET", mpath+"/events", nil)
		t.Fatalf("%s: the target does not equal the source\n source %s\n target %s\n%smirror %v (%v)\ntables %v\nevents %v\n%s", what, want, have, firstDiff(), m["state"], m["stateDetail"], tabs["items"], ev["items"], leader.LogTail(80))
	}
	waitEqual("after the snapshot and the first changes", 6*time.Minute)
	var m map[string]any
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "streaming" {
			break
		}
	}
	if m["state"] != "streaming" {
		t.Fatalf("the mirror is %v (%v), not streaming\ntables %v\nevents %v\n%s", m["state"], m["stateDetail"], leader.Expect(200, "GET", mpath+"/tables", nil)["items"], leader.Expect(200, "GET", mpath+"/events", nil)["items"], leader.LogTail(60))
	}
	// a runner restart in the middle of the stream (KINGRES_TEST_CDC_STATE names the runner's state directory): the runner is killed, changes are made while it is away, and the
	// mirror must come back from its token and the stored schema history and end equal to the source (phase 25, Db2: the schema recovered at the restart lost the scale of a column)
	if st := os.Getenv("KINGRES_TEST_CDC_STATE"); st != "" {
		if n := killRunners(t, st); n == 0 {
			t.Fatalf("no runner found for the state directory %s", st)
		}
		my(e.insertNote(1500, "while-away"))
		my(e.insertNote(1501, "while-away-2"))
		waitEqual("after the runner restart", 6*time.Minute)
		my(e.insertNote(1502, "after-restart"))
		waitEqual("after the runner restart and a change", 3*time.Minute)
	}
	for i, n := range c.Nodes {
		conn := n.ServicePG("mdb")
		_, err := conn.Exec(ctx, "INSERT INTO src.notes VALUES (777777, 'x')")
		_ = conn.Close(ctx)
		if err == nil {
			t.Errorf("server %d: a write by the service role to a mirrored table was accepted", i)
		}
	}

	// a transaction above the spool bound (8 MiB) of the runner's receiver goes through the gate and the applier from the spool file (review of phase 25, H1)
	large := func(from int) {
		if os.Getenv("KINGRES_TEST_CDC_LARGE") != "1" || e.kind != "mysql" {
			return
		}
		sql := fmt.Sprintf("SET SESSION cte_max_recursion_depth = 20000; START TRANSACTION; INSERT INTO %s.%s (id, body) WITH RECURSIVE s (n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM s WHERE n < 12000) SELECT %d + n, REPEAT('x', 1000) FROM s; COMMIT;", e.schema, e.tn("notes"), from)
		if out, err := e.run(sql); err != nil {
			t.Fatalf("the large transaction: %v %s", err, out)
		}
		waitEqual("after a large transaction", 6*time.Minute)
	}
	large(100000)

	// a truncate on the source blocks the table and pauses the mirror (P25-6, P25-11); the target keeps its rows
	// the first heartbeat of the stream (cdc.heartbeatSeconds, set to 10 s above; 60 s by default) gives the progress row the connector's token; a restart before it reads the snapshot again
	time.Sleep(14 * time.Second)
	{
		chk := leader.ServicePG("mdb")
		var pos string
		_ = chk.QueryRow(ctx, "select position::text||' / '||\"order\"::text from kingres_mirror.progress").Scan(&pos)
		chk.Close(ctx)
		t.Logf("progress before the truncate: %s", pos)
	}
	switch {
	case e.truncate != "":
		my(e.truncate)
		deadline := time.Now().Add(2 * time.Minute)
		for time.Now().Before(deadline) {
			if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "paused" {
				break
			}
			time.Sleep(2 * time.Second)
		}
		if m["state"] != "paused" {
			t.Fatalf("a truncate on the source: the mirror is %v (%v), wanted paused\n%v", m["state"], m["stateDetail"], leader.Expect(200, "GET", mpath+"/events", nil)["items"])
		}
		tabs := leader.Expect(200, "GET", mpath+"/tables", nil)
		t.Logf("tables after the truncate: %v", tabs["items"])
		leader.Expect(200, "POST", mpath+"/tables/"+e.schema+"/"+e.tn("notes")+"/apply-truncate", nil)
	case e.truncateRefused:
		if out, err := e.run("TRUNCATE TABLE " + e.schema + "." + e.tn("notes") + ";"); err == nil {
			t.Fatalf("%s: the source accepted a truncate of a captured table: %s", e.name, out)
		} else {
			t.Logf("the source refuses a truncate of a captured table, as the design says: %.200s", err)
		}
	default:
		t.Logf("%s: the source's truncate is not visible to the capture; not tried", e.name)
	}
	large(200000)
	my(e.insertNote(2000, "after"))
	waitEqual("after the truncate step", 4*time.Minute)

	if os.Getenv("KINGRES_TEST_MYSQL_CUTOVER") == "1" || os.Getenv("KINGRES_TEST_CDC_CUTOVER") == "1" {
		my(e.liveItems)
		waitEqual("before the cutover", 4*time.Minute)
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
			if m = leader.Expect(200, "GET", mpath, nil); m["state"] == "streaming" {
				break
			}
		}
		failTask("plan", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover/plan", nil)), 3*time.Minute))
		cut := leader.Expect(200, "GET", mpath+"/cutover", nil)
		plan, _ := cut["plan"].(map[string]any)
		pdigest, _ := cut["planDigest"].(string)
		t.Logf("plan: %v", plan)
		req := map[string]any{"confirm": "the writers of the source are stopped", "planDigest": pdigest, "verification": "checksums", "owner": clustertest.AdminUser}
		var planAcks []string
		if as, _ := plan["requiredAcks"].([]any); len(as) > 0 {
			for _, x := range as {
				planAcks = append(planAcks, fmt.Sprint(x))
			}
			req["acknowledge"] = planAcks
		}
		// what a sequence or a foreign key of the plan needs named
		for _, list := range []string{"sequences", "foreignKeys"} {
			xs, _ := plan[list].([]any)
			for _, x := range xs {
				if m, ok := x.(map[string]any); ok && m["needsAck"] != nil && m["needsAck"] != "" {
					planAcks = append(planAcks, fmt.Sprint(m["needsAck"]))
					req["acknowledge"] = planAcks
				}
			}
		}
		if e.quiet {
			if by, _ := plan["byQuietWindow"].(bool); !by {
				t.Fatalf("%s cannot prove the level, so the plan must say byQuietWindow: %v", e.name, plan)
			}
			planAcks = append(planAcks, "level_by_quiet_window") // the acknowledgement the plan implies
			req["acknowledge"] = planAcks
		}
		// The source is idle for longer than the heartbeat (cdc.heartbeatSeconds, 10 s above) before the writer starts: the connector fires a heartbeat at the first event after an
		// idle time, which is the first event of the writer's first transaction. The first row of the writer must still arrive (the position of that heartbeat and of that
		// transaction can be the same, see cce.Covered).
		time.Sleep(12 * time.Second)
		// a writer that was not stopped: the level refuses it
		stop := make(chan struct{})
		wdone := make(chan struct{})
		go func() {
			defer close(wdone)
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = e.run(e.insertNote(50000+i, "writer"))
				time.Sleep(300 * time.Millisecond)
			}
		}()
		res := leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 6*time.Minute)
		close(stop)
		<-wdone
		t.Logf("level with a writer: %v %v", res["state"], res["error"])
		if res["state"] == "done" || !strings.Contains(fmt.Sprint(res["error"]), "writers_active") && !strings.Contains(fmt.Sprint(res["error"]), "cutover_not_level") {
			t.Fatalf("a writer that was not stopped must be found by the level: %v", res)
		}
		cres := leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 15*time.Minute)
		// a kind that proves the level by a quiet window refuses (retryable) while the last commit is younger than the window: the administrator waits and asks again
		for try := 0; e.quiet && try < 3 && cres["state"] != "done" && strings.Contains(fmt.Sprint(cres["error"]), "writers_active"); try++ {
			t.Logf("the quiet window is not over yet: %v", cres["error"])
			time.Sleep(40 * time.Second)
			cres = leader.WaitTask(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/cutover", req)), 15*time.Minute)
		}
		if cres["state"] != "done" {
			t.Logf("the first difference after the failure:\n%s", firstDiff())
			t.Logf("the cutover record after the failure: %v", leader.Expect(200, "GET", mpath+"/cutover", nil))
			t.Logf("the events after the failure: %v", leader.Expect(200, "GET", mpath+"/events", nil)["items"])
		}
		failTask("cutover", cres)
		cut = leader.Expect(200, "GET", mpath+"/cutover", nil)
		t.Logf("cutover record: phase %v verification %v", cut["phase"], cut["verification"])
		failTask("finish", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/finish", map[string]any{"confirm": "finish the mirror: this cannot be undone", "owner": clustertest.AdminUser})), 8*time.Minute))
		finished = true
		if m = leader.Expect(200, "GET", mpath, nil); m["state"] != "finished" {
			t.Fatalf("after the finish the mirror is %v (%v)\n%s", m["state"], m["stateDetail"], leader.LogTail(80))
		}
		chk := leader.MustPG(clustertest.AdminUser, clustertest.AdminPass, "mdb")
		defer chk.Close(ctx)
		// the schema that the preparation made is nobody's but the owner's and the service role's: no entry for PUBLIC (grantee 0) in its privileges
		var publicEntries int
		if err := chk.QueryRow(ctx, "select count(*) from pg_catalog.pg_namespace n, pg_catalog.aclexplode(n.nspacl) a where n.nspname = 'src' and a.grantee = 0").Scan(&publicEntries); err != nil || publicEntries != 0 {
			t.Errorf("the schema src has %d privilege entries for PUBLIC (%v)", publicEntries, err)
		}
		var srcItems, items int
		_, _ = fmt.Sscan(my(e.itemCount), &srcItems)
		if err := chk.QueryRow(ctx, "select count(*) from src.items").Scan(&items); err != nil || items != srcItems {
			t.Errorf("items %d/%d %v", items, srcItems, err)
		}
		var newID, maxSrc int64
		_, _ = fmt.Sscan(my(e.itemMax), &maxSrc)
		if err := chk.QueryRow(ctx, "INSERT INTO src.items ("+e.tcol("ref_id")+", "+e.tcol("label")+") VALUES (1, 'after') RETURNING "+e.tcol("id")).Scan(&newID); err != nil {
			t.Errorf("a new item after the finish: %v", err)
		} else if newID <= maxSrc {
			t.Errorf("the identity hands out %d, not above the source's %d", newID, maxSrc)
		}
		if e.checkDefaults != nil {
			e.checkDefaults(t, plan, chk, newID)
		}
		if _, err := chk.Exec(ctx, "INSERT INTO src.items ("+e.tcol("ref_id")+", "+e.tcol("label")+") VALUES (9999, 'orphan')"); err == nil {
			t.Errorf("the foreign key of items is not enforced")
		}
		if got, want := tgtState(), srcState(); got != want {
			t.Errorf("after the finish the target differs from the source:\n source %s\n target %s\n%s", want, got, firstDiff())
		}
		return
	}
	failTask("stop", leader.WaitTaskDone(clustertest.TaskID(leader.Expect(202, "POST", mpath+"/stop", map[string]any{"tables": "keep", "confirm": "stop the mirror"})), 5*time.Minute))
	if m = leader.Expect(200, "GET", mpath, nil); m["state"] != "stopped" {
		t.Fatalf("after the stop the mirror is %v (%v)", m["state"], m["stateDetail"])
	}
	if got, want := tgtState(), srcState(); got != want {
		t.Errorf("the kept tables differ from the source:\n source %s\n target %s\n%s", want, got, firstDiff())
	}
}

// dockerSQL runs a batch in a container: the command is the client's argument list, the batch goes to its standard input.
func dockerSQL(ctr string, prefix, suffix string, args ...string) func(sql string) (string, error) {
	return dockerSQLAs("", ctr, prefix, suffix, args...)
}

// dockerSQLAs is dockerSQL as a user of the container.
func dockerSQLAs(user, ctr string, prefix, suffix string, args ...string) func(sql string) (string, error) {
	opts := []string{"exec", "-i"}
	if user != "" {
		opts = append(opts, "-u", user)
	}
	return func(sql string) (string, error) {
		cmd := exec.Command("docker", append(append(append([]string{}, opts...), ctr), args...)...)
		cmd.Stdin = strings.NewReader(prefix + sql + suffix)
		out, err := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
}

// rawCol is the name of a target column as the REST operations take it (unquoted).
func (e *dbzEngine) rawCol(c string) string { return c }
