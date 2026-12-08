// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package transferconn

import (
	"context"
	"fmt"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/instance"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgtest"
)

// The adapter of the target against a real server over TLS, with a login whose role has standard_conforming_strings off and a search path of its own (review F6): every
// session of the adapter says otherwise at the start. Also the reads that the push does on the target: the sequences of the tables, the state of a sequence the login
// cannot read, the markers of the support objects and the statements of a support object and its marker in one command, in a schema that is not public.
func TestTargetSessionSettingsAndReadsOnARealServer(t *testing.T) {
	hba := []instance.HBARule{{Type: "hostssl", Databases: []string{"all"}, Users: []string{"all"}, Address: "127.0.0.0/8", Method: "scram-sha-256"}}
	in := pgtest.Start(t, hba)
	ctx := context.Background()
	certFile, keyFile, ca := tlsAuthority(t, t.TempDir())
	admin := in.Connect(t, "postgres")
	for _, q := range []string{"ALTER SYSTEM SET ssl = on", fmt.Sprintf("ALTER SYSTEM SET ssl_cert_file = '%s'", certFile), fmt.Sprintf("ALTER SYSTEM SET ssl_key_file = '%s'", keyFile)} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := in.Manager.Stop(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if err := in.Manager.Start(ctx, 1); err != nil {
		t.Fatal(err)
	}
	admin = in.Connect(t, "postgres")
	for _, q := range []string{
		"CREATE ROLE p_off LOGIN PASSWORD 'off-pass'",
		"ALTER ROLE p_off SET search_path = public, pg_temp",
		"ALTER ROLE p_off SET statement_timeout = 0",
		"GRANT CREATE ON DATABASE postgres TO p_off",
		"GRANT CREATE ON SCHEMA public TO p_off",
		// a sequence of the admin that the login cannot read
		"CREATE SEQUENCE public.hidden_seq",
		"SELECT nextval('public.hidden_seq')",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// A role whose default is standard_conforming_strings = off: PostgreSQL 19 no longer has the setting (0A000), so the part of the test that depends on it is made
	// on the earlier majors only.
	roleDefaultOff := true
	if _, err := admin.Exec(ctx, "ALTER ROLE p_off SET standard_conforming_strings = off"); err != nil {
		if !strings.Contains(err.Error(), "0A000") {
			t.Fatal(err)
		}
		roleDefaultOff = false
		t.Log("this major has no standard_conforming_strings = off")
	}
	g := &Guard{LocalAddrs: func() ([]netip.Addr, error) { return nil, nil }, allow: func(a netip.Addr) bool { return a.IsLoopback() }}
	tgt := &Target{Guard: g, Conn: Connection{Purpose: PurposeTarget, Host: "127.0.0.1", Port: in.Port, Database: "postgres", User: "p_off", SSLMode: SSLVerifyFull},
		Secrets: Secrets{SecretPassword: []byte("off-pass"), SecretRootCertificate: ca}, Timeout: 10 * time.Second}
	defer tgt.Close(ctx)
	textOf := func(st livetransfer.Stmt) string {
		s, err := tgt.QueryText(ctx, st)
		if err != nil {
			t.Fatalf("%s: %v", st.SQL, err)
		}
		return s
	}
	text := func(sql string) string { return textOf(livetransfer.Stmt{SQL: sql}) }
	if roleDefaultOff {
		var n int
		if err := admin.QueryRow(ctx, "SELECT count(*) FROM pg_db_role_setting s JOIN pg_roles r ON r.oid = s.setrole WHERE r.rolname = 'p_off' AND 'standard_conforming_strings=off' = ANY (s.setconfig)").Scan(&n); err != nil || n != 1 {
			t.Fatalf("the role default is not in the catalogue: %d %v", n, err)
		}
	}
	// the role's own defaults are overridden by the startup parameters of the session
	for sql, want := range map[string]string{"SHOW standard_conforming_strings": "on", "SHOW search_path": "pg_catalog", "SHOW statement_timeout": "5min", "SELECT length('a\\b')::text": "3"} {
		if got := text(sql); got != want {
			t.Errorf("%s: %q, want %q", sql, got, want)
		}
	}
	// the session of a statement that carries the password says the same: a DO block that refuses when the setting differs
	check := livetransfer.Stmt{SQL: `DO $$ BEGIN IF current_setting('standard_conforming_strings') <> 'on' OR current_setting('search_path') <> 'pg_catalog' THEN RAISE EXCEPTION 'session settings'; END IF; END $$`}
	if err := tgt.ExecSecret(ctx, nil, check); err != nil {
		t.Errorf("ExecSecret: %v", err)
	}
	if err := tgt.Exec(ctx, check); err != nil {
		t.Errorf("Exec: %v", err)
	}
	// a support object and its marker in one command, in a schema that is not public, and the markers read back
	id := livetransfer.Identity{ID: 7, NameHex: "a1b2c3d4", ClusterID: "c-pg-test"}
	var cmd []string
	for _, s := range []string{"CREATE SCHEMA IF NOT EXISTS app3", "CREATE SEQUENCE app3.q", "CREATE TYPE app3.mood AS ENUM ('a', 'b')", "CREATE DOMAIN app3.code AS text",
		"CREATE TABLE app3.t (id bigint DEFAULT nextval('app3.q'::regclass), s serial, m app3.mood, c app3.code)"} {
		cmd = append(cmd, s)
	}
	for _, o := range [][3]string{{livetransfer.KindSequence, "app3", "q"}, {livetransfer.KindType, "app3", "mood"}, {livetransfer.KindDomain, "app3", "code"}, {livetransfer.KindTable, "app3", "t"}} {
		mk, err := livetransfer.SetObjectMarker(id, o[0], o[1], o[2])
		if err != nil {
			t.Fatal(err)
		}
		cmd = append(cmd, mk.SQL)
	}
	if err := tgt.Exec(ctx, livetransfer.Stmt{SQL: strings.Join(cmd, ";\n")}); err != nil {
		t.Fatalf("the support objects in one command: %v", err)
	}
	for _, o := range [][3]string{{livetransfer.KindSequence, "app3", "q"}, {livetransfer.KindType, "app3", "mood"}, {livetransfer.KindDomain, "app3", "code"}, {livetransfer.KindTable, "app3", "t"}} {
		found, comment, err := tgt.Exists(ctx, o[0], o[1]+"."+o[2])
		if err != nil || !found || !id.OwnsMarker(comment) {
			t.Errorf("%v: %v %q %v", o, found, comment, err)
		}
		rm, err := livetransfer.ReadObjectMarker(o[0], o[1], o[2])
		if o[0] == livetransfer.KindTable {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if c := textOf(rm); !id.OwnsMarker(c) {
			t.Errorf("ReadObjectMarker %v: %q", o, c)
		}
	}
	// an object that is not there reads as absent, not as a marker, and is not found
	rm, _ := livetransfer.ReadObjectMarker(livetransfer.KindDomain, "app3", "nothing")
	if s, err := tgt.QueryText(ctx, livetransfer.Stmt{SQL: rm.SQL, Args: rm.Args}); err != nil || s != livetransfer.AbsentMarker {
		t.Errorf("a missing domain: %q %v", s, err)
	}
	if found, _, err := tgt.Exists(ctx, livetransfer.KindSequence, "app3.nothing"); err != nil || found {
		t.Errorf("a missing sequence: %v %v", found, err)
	}
	// the sequences that a table uses: the one of its default and the one of its serial column
	names, err := tgt.TableSequences(ctx, []string{`"app3"."t"`})
	if err != nil || len(names) != 2 || names[0] != "app3.q" || names[1] != "app3.t_s_seq" {
		t.Errorf("TableSequences: %v %v", names, err)
	}
	// a sequence that this login cannot read is an error of that sequence; one that it can read answers
	sts, err := tgt.Sequences(ctx, []string{"app3.q", "public.hidden_seq", "app3.nothing"})
	if err != nil || len(sts) != 3 {
		t.Fatalf("%+v %v", sts, err)
	}
	if !sts[0].Found || sts[0].Err != nil || sts[0].Called || sts[0].Last != 1 {
		t.Errorf("a fresh sequence: %+v", sts[0])
	}
	if !sts[1].Found || sts[1].Err == nil {
		t.Errorf("a sequence that the login may not read: %+v", sts[1])
	}
	if sts[2].Found {
		t.Errorf("a missing sequence: %+v", sts[2])
	}
	// the state of the tables of a subscription that does not exist: no row, no error
	if st, err := tgt.TableStates(ctx, id); err != nil || len(st) != 0 {
		t.Errorf("TableStates: %v %v", st, err)
	}
	// a name with a quote is quoted as a name: it is found nowhere and nothing runs
	if found, _, err := tgt.Exists(ctx, livetransfer.KindSequence, `app3."q`); err != nil || found {
		t.Errorf("a name with a quote: %v %v", found, err)
	}
}
