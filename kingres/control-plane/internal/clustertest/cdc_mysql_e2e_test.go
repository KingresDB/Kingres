// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package clustertest_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The permanent mirror of a MySQL source end to end (phase 25, the Debezium kinds): a cluster of three servers, a MySQL 8.4 server in a container (binary log with row images,
// GTID mode off or on, TLS with a CA of the trial), the runner of the kingres-cdc package started by a socket that the trial's script provides (KINGRES_TEST_CDC_SOCKET), and one
// mirror with a distributed table, a reference table and two local tables, driven only through the REST operations (the body is runDbzMirrorE2E). The test runs only when the script
// has made the container and the socket and named them in the environment.
//
//	KINGRES_TEST_MYSQL_CONTAINER  the name of the container (the test runs the mysql client inside it)
//	KINGRES_TEST_MYSQL_PORT       the port it publishes on 127.0.0.1
//	KINGRES_TEST_MYSQL_CA         the file of the CA that signed its certificate (the certificate names 127.0.0.1)
//	KINGRES_TEST_CDC_SOCKET       the unix socket whose connections are runners
//	KINGRES_TEST_MYSQL_KIND       mariadb: the same trial against a MariaDB container (its client is named in KINGRES_TEST_MYSQL_CLIENT); MariaDB always has GTIDs
//	KINGRES_TEST_MYSQL_GTID       1: the MySQL server runs with GTID mode ON (the trial then gives no no_gtid acknowledgement)
//	KINGRES_TEST_MYSQL_CUTOVER    1: the life goes on to the cutover and the finish
func TestCdcMirrorMySQLEndToEnd(t *testing.T) {
	ctr, port, caFile, sock := os.Getenv("KINGRES_TEST_MYSQL_CONTAINER"), os.Getenv("KINGRES_TEST_MYSQL_PORT"), os.Getenv("KINGRES_TEST_MYSQL_CA"), os.Getenv("KINGRES_TEST_CDC_SOCKET")
	if ctr == "" || port == "" || caFile == "" || sock == "" {
		t.Skip("needs the MySQL container and the runner socket of the trial script")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	pnum, _ := strconv.Atoi(port)
	kind, client, acks := "mysql", "mysql", []string{"no_gtid"}
	if os.Getenv("KINGRES_TEST_MYSQL_KIND") == "mariadb" {
		kind, client, acks = "mariadb", "mariadb", nil
	}
	if os.Getenv("KINGRES_TEST_MYSQL_GTID") == "1" {
		acks = nil
	}
	sh := dockerSQL(ctr, "", "", client, "-uroot", "-prootpw", "-N", "-B", "--init-command=SET SESSION group_concat_max_len=268435456")
	n10 := "(SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7 UNION SELECT 8 UNION SELECT 9)"
	e := &dbzEngine{
		name: kind, kind: kind, host: "127.0.0.1", port: pnum, database: "src", user: "dbz", pass: "dbzpw", ca: ca, ackIDs: acks, schema: "src",
		tn: func(s string) string { return s },
		run: func(sql string) (string, error) {
			out, err := sh(sql)
			return strings.TrimSpace(strings.ReplaceAll(out, "mysql: [Warning] Using a password on the command line interface can be insecure.\n", "")), err
		},
		ddl: []string{"DROP DATABASE IF EXISTS src; CREATE DATABASE src;" +
			"CREATE TABLE src.orders (id BIGINT PRIMARY KEY, tenant INT NOT NULL, v VARCHAR(100), amount DECIMAL(12,2), born DATETIME(6));" +
			"CREATE TABLE src.refs (id INT PRIMARY KEY, v VARCHAR(50));" +
			"CREATE TABLE src.notes (id INT PRIMARY KEY, body TEXT);" +
			"CREATE TABLE src.items (id INT AUTO_INCREMENT PRIMARY KEY, ref_id INT NOT NULL, label VARCHAR(30), " +
			// the column defaults of issue 121
			"qty INT NOT NULL DEFAULT 5, state VARCHAR(10) DEFAULT 'new', made TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP(3), seen DATETIME DEFAULT CURRENT_TIMESTAMP, code VARCHAR(36) DEFAULT (uuid()), zd DATE NOT NULL DEFAULT '2000-01-02', zn DATETIME NULL, dm DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6), dl DATETIME(6) NOT NULL DEFAULT '2021-03-04 05:06:07.123456', tz TIMESTAMP(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6), CONSTRAINT fk_items_ref FOREIGN KEY (ref_id) REFERENCES src.refs (id));"},
		seed: []string{
			"INSERT INTO src.orders SELECT n, n % 7, CONCAT('row', n), n / 4, TIMESTAMPADD(MINUTE, n, '2026-01-01 00:00:00.123456') FROM (SELECT a.N + b.N * 10 + c.N * 100 + d.N * 1000 + 1 AS n FROM " +
				n10 + " a, " + n10 + " b, " + n10 + " c, (SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3) d) x;",
			"INSERT INTO src.refs VALUES (1,'ref1'),(2,'ref2'),(3,'ref3'),(4,'ref4'),(5,'ref5'); INSERT INTO src.items (ref_id, label) VALUES (1,'a'),(2,'b'),(3,'c'),(4,'d'),(5,'e'); INSERT INTO src.items (ref_id, label, state) VALUES (1, 'snap-null', NULL); SET SESSION sql_mode=''; INSERT INTO src.items (ref_id, label, zd, zn, dl, tz) VALUES (1,'zero-snap','0000-00-00','0000-00-00 00:00:00','2020-00-00 12:34:56','0000-00-00 00:00:00'), (1,'part-snap','2020-00-15',NULL,'0000-00-00 00:00:00','0000-00-00 00:00:00'); INSERT INTO src.notes VALUES (1,'n1'),(2,'n2'),(3,'n3'),(4,'n4'),(5,'n5'),(6,'n6'),(7,'n7'),(8,'n8'),(9,'n9'),(10,'n10'),(11,'n11'),(12,'n12');"},
		live1: []string{"UPDATE src.orders SET v = 'live-update' WHERE id % 10 = 0; DELETE FROM src.orders WHERE id % 97 = 0;" +
			"UPDATE src.refs SET v = 'changed' WHERE id < 3; INSERT INTO src.notes VALUES (1000, 'late'), (1001, 'later'); DELETE FROM src.notes WHERE id < 4;"},
		live2: []string{"INSERT INTO src.orders SELECT n, n % 7, CONCAT('live', n), n / 8, NOW(6) FROM (SELECT 5001 + a.N + b.N * 10 + c.N * 100 AS n FROM " +
			n10 + " a, " + n10 + " b, (SELECT 0 N UNION SELECT 1 UNION SELECT 2 UNION SELECT 3 UNION SELECT 4 UNION SELECT 5 UNION SELECT 6 UNION SELECT 7) c) x;"},
		insertNote: func(id int, body string) string {
			return fmt.Sprintf("INSERT INTO src.notes VALUES (%d, '%s');", id, body)
		},
		truncate:  "TRUNCATE TABLE src.notes",
		liveItems: "INSERT INTO src.items (ref_id, label) VALUES (2, 'live'), (3, 'live2'); INSERT INTO src.items (ref_id, label, state) VALUES (4, 'live-null', NULL); UPDATE src.items SET state = NULL WHERE label = 'live'; SET SESSION sql_mode=''; INSERT INTO src.items (ref_id, label, zd, zn, dl, tz) VALUES (5,'zero-live','0000-00-00','2020-05-00 01:02:03','2020-05-00 12:34:56','0000-00-00 00:00:00'); UPDATE src.items SET zd = '0000-00-00', zn = '0000-00-00 00:00:00' WHERE label = 'a'",
		itemCount: "SELECT COUNT(*) FROM src.items", itemMax: "SELECT MAX(id) FROM src.items",
		col: func(kind, name string) string {
			switch kind {
			case "t":
				return "COALESCE(DATE_FORMAT(" + name + ",'%Y-%m-%d %H:%i:%s.%f'),'~')"
			case "i":
				return name
			}
			return "COALESCE(" + name + ",'~')"
		},
		concat: func(p []string) string { return "CONCAT(" + strings.Join(p, ",'|',") + ")" },
	}
	check := defaultsCheck([]string{"dl", "dm", "made", "qty", "seen", "state", "tz", "zd"}, []string{"code"},
		"qty = 5 AND state = 'new' AND made > now() - interval '10 minutes' AND seen IS NOT NULL AND code IS NULL AND zd = '2000-01-02' AND zn IS NULL AND dm > now() - interval '10 minutes' AND dl = '2021-03-04 05:06:07.123456' AND tz > now() - interval '10 minutes'")
	e.checkDefaults = func(t *testing.T, plan map[string]any, chk *pgx.Conn, newID int64) {
		t.Helper()
		check(t, plan, chk, newID)
		// the zero and partial-zero dates: 0001-01-01 in the NOT NULL column (never its default '2000-01-02' or 1970-01-01), NULL in the nullable one, from the snapshot, a streamed insert and a streamed update
		var got string
		if err := chk.QueryRow(context.Background(), "SELECT string_agg(label || '=' || zd || ',' || coalesce(zn::text, 'null'), ';' ORDER BY label COLLATE \"C\") FROM src.items WHERE label IN ('a', 'part-snap', 'zero-live', 'zero-snap')").Scan(&got); err != nil ||
			got != "a=0001-01-01,null;part-snap=0001-01-01,null;zero-live=0001-01-01,null;zero-snap=0001-01-01,null" {
			t.Errorf("the zero dates on the target: %q %v", got, err)
		}
		if err := chk.QueryRow(context.Background(), "SELECT string_agg(label || '=' || dl || ',' || (tz = timestamptz '0001-01-01 00:00:00+00'), ';' ORDER BY label COLLATE \"C\") FROM src.items WHERE label IN ('part-snap', 'zero-live', 'zero-snap')").Scan(&got); err != nil ||
			got != "part-snap=0001-01-01 00:00:00,true;zero-live=0001-01-01 00:00:00,true;zero-snap=0001-01-01 00:00:00,true" {
			t.Errorf("the zero DATETIME(6) values on the target: %q %v", got, err)
		}
	}
	runDbzMirrorE2E(t, e)
}
