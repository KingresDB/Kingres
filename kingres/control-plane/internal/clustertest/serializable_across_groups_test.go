// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/clustertest"
)

// Issue 54: two SERIALIZABLE transactions that each read the rows of two shard groups and write different rows both commit, because
// PostgreSQL finds a serialization anomaly per node (ADR 0064). The setting kingres_shard.serializable_across_groups says so: with warn
// (the default) both sessions get one WARNING and both commit, which is the anomaly the setting reports and does not prevent; with refuse
// the statement that reaches the second group fails with SQLSTATE 0A000 and nothing is written; with allow nothing is said.

const serWarningText = "a SERIALIZABLE transaction reached a second shard group"

// serSession is a service session of the leader (a superuser: the setting is a superuser setting) that remembers the notices it got.
type serSession struct {
	conn    *pgx.Conn
	mu      sync.Mutex
	notices []string
}

func serOpen(t *testing.T, n *clustertest.Node, db string) *serSession {
	t.Helper()
	pw, err := os.ReadFile(filepath.Join(n.DataDir, "service-credentials"))
	if err != nil {
		t.Fatalf("service credentials: %v", err)
	}
	cfg, err := pgx.ParseConfig("")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Host, cfg.Port, cfg.Database, cfg.User, cfg.Password = "127.0.0.1", uint16(n.PGPort), db, "kingresd", strings.TrimSpace(string(pw)) //nolint:gosec // test ports
	cfg.TLSConfig, cfg.Fallbacks, cfg.ConnectTimeout = nil, nil, 10*time.Second
	s := &serSession{}
	cfg.OnNotice = func(_ *pgconn.PgConn, e *pgconn.Notice) {
		s.mu.Lock()
		s.notices = append(s.notices, e.Severity+": "+e.Message)
		s.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s.conn, err = pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(func() { _ = s.conn.Close(context.Background()) })
	return s
}

func (s *serSession) exec(q string) error {
	_, err := s.conn.Exec(context.Background(), q)
	return err
}

func (s *serSession) count(q string) (int, error) {
	var n int
	err := s.conn.QueryRow(context.Background(), q).Scan(&n)
	return n, err
}

// warnings is the number of the warnings of the setting that this session got.
func (s *serSession) warnings() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := 0
	for _, m := range s.notices {
		if strings.HasPrefix(m, "WARNING: ") && strings.Contains(m, serWarningText) {
			c++
		}
	}
	return c
}

func serSQLState(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func TestSerializableAcrossGroupsIssue54(t *testing.T) {
	c := clustertest.FormWith(t, 3, func(leader *clustertest.Node) {
		body := leader.Expect(202, "POST", "/databases", map[string]any{"name": "wal", "sharding": map[string]any{"enabled": true, "bucketCount": 12}})
		leader.WaitTaskDone(clustertest.TaskID(body), 4*time.Minute)
	})
	leader := c.Leader()
	setup := serOpen(t, leader, "wal")
	for _, q := range []string{
		`CREATE TABLE wallets (id int PRIMARY KEY, owner text, balance int)`,
		`SELECT kingres.create_distributed_table('wallets', 'id')`,
		`INSERT INTO wallets SELECT g, 'owner' || g, 1000 FROM generate_series(1, 40) g`,
	} {
		if err := setup.exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// two wallets on different groups (the issue says 1 and 5)
	group := func(id int) int {
		n, err := setup.count(`SELECT m.group_id FROM kingres.bucket_map m
			WHERE m.colocation_id = (SELECT colocation_id FROM kingres.dist_table WHERE relid = 'wallets'::regclass)
			  AND m.bucket = kingres.bucket_for((SELECT colocation_id FROM kingres.dist_table WHERE relid = 'wallets'::regclass), ` + serItoa(id) + `)`)
		if err != nil {
			t.Fatalf("group of wallet %d: %v", id, err)
		}
		return n
	}
	a, b := 1, 0
	for id := 2; id <= 40; id++ {
		if group(id) != group(a) {
			b = id
			break
		}
	}
	if b == 0 {
		t.Fatal("every wallet is on one group")
	}
	t.Logf("wallet %d is on group %d, wallet %d on group %d", a, group(a), b, group(b))

	reset := func() {
		if err := setup.exec(`UPDATE wallets SET balance = 1000`); err != nil {
			t.Fatal(err)
		}
	}
	setMode := func(mode string) {
		q := `ALTER DATABASE wal RESET kingres_shard.serializable_across_groups`
		if mode != "" {
			q = `ALTER DATABASE wal SET kingres_shard.serializable_across_groups = '` + mode + `'`
		}
		if err := setup.exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// the exact steps of the issue: both read the two wallets, each updates one of them, both commit
	skewOn := func(node *clustertest.Node) (sa, sb *serSession, errs [6]error) {
		sa, sb = serOpen(t, node, "wal"), serOpen(t, node, "wal")
		count := `SELECT count(*) FROM wallets WHERE id IN (` + serItoa(a) + `, ` + serItoa(b) + `) AND balance = 1000`
		for i, s := range []*serSession{sa, sb} {
			if err := s.exec(`BEGIN ISOLATION LEVEL SERIALIZABLE`); err != nil {
				t.Fatal(err)
			}
			n, err := s.count(count)
			if err != nil {
				errs[i] = err
				continue
			}
			if n != 2 {
				t.Fatalf("session %d sees %d wallets with balance 1000", i, n)
			}
		}
		if errs[0] == nil {
			errs[2] = sa.exec(`UPDATE wallets SET balance = 0 WHERE id = ` + serItoa(a))
		}
		if errs[1] == nil {
			errs[3] = sb.exec(`UPDATE wallets SET balance = 0 WHERE id = ` + serItoa(b))
		}
		if errs[0] == nil && errs[2] == nil {
			errs[4] = sa.exec(`COMMIT`)
		}
		if errs[1] == nil && errs[3] == nil {
			errs[5] = sb.exec(`COMMIT`)
		}
		return
	}
	skew := func() (*serSession, *serSession, [6]error) { return skewOn(leader) }

	t.Run("the default is warn: both commit, both got the warning", func(t *testing.T) {
		reset()
		var v string
		if err := serOpen(t, leader, "wal").conn.QueryRow(context.Background(), `SHOW kingres_shard.serializable_across_groups`).Scan(&v); err != nil || v != "warn" {
			t.Fatalf("the setting is %q (%v)", v, err)
		}
		sa, sb, errs := skew()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
		}
		if sa.warnings() != 1 || sb.warnings() != 1 {
			t.Errorf("warnings: %d and %d (want one each)\n%v\n%v", sa.warnings(), sb.warnings(), sa.notices, sb.notices)
		}
		left, err := setup.count(`SELECT count(*) FROM wallets WHERE id IN (` + serItoa(a) + `, ` + serItoa(b) + `) AND balance = 1000`)
		if err != nil || left != 0 {
			t.Errorf("both wrote, so no wallet keeps 1000: %d (%v): this is the write skew of issue 54, reported and not prevented", left, err)
		}
	})

	t.Run("refuse: the statement that reaches the second group fails with 0A000 and nothing is written", func(t *testing.T) {
		reset()
		setMode("refuse")
		defer setMode("")
		sa, sb, errs := skew()
		failed := 0
		for i, err := range errs {
			if err == nil {
				continue
			}
			failed++
			if code := serSQLState(err); code != "0A000" || !strings.Contains(err.Error(), "cannot work on more than one shard group") {
				t.Errorf("step %d: SQLSTATE %q: %v", i, code, err)
			}
		}
		if failed == 0 {
			t.Fatal("no session was refused")
		}
		_ = sa.exec(`ROLLBACK`)
		_ = sb.exec(`ROLLBACK`)
		if sa.warnings()+sb.warnings() != 0 {
			t.Errorf("a refused transaction also warned: %v %v", sa.notices, sb.notices)
		}
		left, err := setup.count(`SELECT count(*) FROM wallets WHERE balance = 1000`)
		if err != nil || left != 40 {
			t.Errorf("nothing was written: %d of 40 wallets keep 1000 (%v)", left, err)
		}
		// one group is fine under refuse
		s := serOpen(t, leader, "wal")
		if err := s.exec(`BEGIN ISOLATION LEVEL SERIALIZABLE`); err != nil {
			t.Fatal(err)
		}
		if n, err := s.count(`SELECT count(*) FROM wallets WHERE id = ` + serItoa(a)); err != nil || n != 1 {
			t.Errorf("one wallet: %d %v", n, err)
		}
		if err := s.exec(`UPDATE wallets SET balance = 1000 WHERE id = ` + serItoa(a)); err != nil {
			t.Errorf("a write to one group: %v", err)
		}
		if err := s.exec(`COMMIT`); err != nil {
			t.Errorf("commit: %v", err)
		}
	})

	t.Run("allow: nothing is said", func(t *testing.T) {
		reset()
		setMode("allow")
		defer setMode("")
		sa, sb, errs := skew()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
		}
		if sa.warnings()+sb.warnings() != 0 {
			t.Errorf("warnings with allow: %v %v", sa.notices, sb.notices)
		}
	})

	t.Run("READ COMMITTED and REPEATABLE READ are not looked at, even with refuse", func(t *testing.T) {
		reset()
		setMode("refuse")
		defer setMode("")
		for _, level := range []string{"READ COMMITTED", "REPEATABLE READ"} {
			s := serOpen(t, leader, "wal")
			if err := s.exec(`BEGIN ISOLATION LEVEL ` + level); err != nil {
				t.Fatal(err)
			}
			if n, err := s.count(`SELECT count(*) FROM wallets WHERE id IN (` + serItoa(a) + `, ` + serItoa(b) + `)`); err != nil || n != 2 {
				t.Errorf("%s: %d %v", level, n, err)
			}
			if err := s.exec(`COMMIT`); err != nil {
				t.Errorf("%s: %v", level, err)
			}
			if s.warnings() != 0 {
				t.Errorf("%s: %v", level, s.notices)
			}
		}
	})

	// The whole cluster: the value set once through the configuration API at the database level reaches every server, so a session on a server that is not
	// the leader is refused too (the 0.5.4 retest of issue 54: ALTER DATABASE in SQL changed one server only).
	t.Run("the configuration API sets it for the whole cluster, at the database level", func(t *testing.T) {
		const name = "kingres_shard.serializable_across_groups"
		reset()
		p := cfgParam(t, leader, name)
		t.Logf("parameter: kind %v levels %v clusterOnly %v", p["kind"], p["levels"], p["clusterOnly"])
		cfgApplyDone(t, leader, cfgChange(name, "database", "wal", "refuse"))
		defer func() {
			_, _ = leader.Do("POST", "/config/changes", map[string]any{"changes": []map[string]any{cfgChange(name, "database", "wal", nil)}}, nil)
		}()
		for _, n := range c.Nodes {
			var v string
			if err := serOpen(t, n, "wal").conn.QueryRow(context.Background(), `SHOW `+name).Scan(&v); err != nil || v != "refuse" {
				t.Errorf("node %d: the setting is %q (%v)", n.Index, v, err)
			}
		}
		follower := c.Nodes[1]
		sa, sb, errs := skewOn(follower)
		failed := 0
		for i, err := range errs {
			if err == nil {
				continue
			}
			failed++
			if code := serSQLState(err); code != "0A000" {
				t.Errorf("step %d on node %d: SQLSTATE %q: %v", i, follower.Index, code, err)
			}
		}
		if failed == 0 {
			t.Fatalf("no session on node %d was refused", follower.Index)
		}
		_ = sa.exec(`ROLLBACK`)
		_ = sb.exec(`ROLLBACK`)
		// never for one server or one server group: one weaker server undermines refuse
		for _, ch := range []map[string]any{cfgChange(name, "server", follower.Host, "allow"), cfgChange(name, "serverGroup", "x", "allow")} {
			st, o := leader.Do("POST", "/config/changes", map[string]any{"changes": []map[string]any{ch}}, nil)
			if st != 422 || o["code"] != "config_level_not_allowed" {
				t.Errorf("%v: status %d code %v, want 422 config_level_not_allowed: %v", ch, st, o["code"], o)
			}
		}
		// the cluster level reaches every server too, once the database level is gone
		cfgApplyDone(t, leader, cfgChange(name, "database", "wal", nil))
		cfgApplyDone(t, leader, cfgChange(name, "cluster", "", "refuse"))
		defer cfgApplyDone(t, leader, cfgChange(name, "cluster", "", nil))
		for _, n := range c.Nodes {
			var v string
			if err := serOpen(t, n, "wal").conn.QueryRow(context.Background(), `SHOW `+name).Scan(&v); err != nil || v != "refuse" {
				t.Errorf("node %d: the cluster-level setting is %q (%v)", n.Index, v, err)
			}
		}
		sc, sd, errs2 := skewOn(c.Nodes[2])
		refused := 0
		for _, err := range errs2 {
			if err != nil && serSQLState(err) == "0A000" {
				refused++
			}
		}
		if refused == 0 {
			t.Errorf("no session on node %d was refused with the cluster-level value: %v", c.Nodes[2].Index, errs2)
		}
		_ = sc.exec(`ROLLBACK`)
		_ = sd.exec(`ROLLBACK`)
	})
}

func serItoa(n int) string { return strconv.Itoa(n) }
