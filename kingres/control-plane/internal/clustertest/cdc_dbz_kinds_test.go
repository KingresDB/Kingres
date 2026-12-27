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
	"time"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcstore"
	"github.com/jackc/pgx/v5"
)

// The kinds SQL Server, Oracle and Db2 of the mirror's end-to-end trial (the body is runDbzMirrorE2E, the MySQL and MariaDB kinds are in cdc_mysql_e2e_test.go). Each test runs
// only when the script of the trial has made the container and the runner socket and named them in the environment (KIND is MSSQL, ORACLE or DB2):
//
//	KINGRES_TEST_<KIND>_CONTAINER  the name of the container (the test runs the client of the engine inside it)
//	KINGRES_TEST_<KIND>_PORT       the port it publishes on 127.0.0.1 (Oracle and Db2: the TLS port)
//	KINGRES_TEST_<KIND>_CA         the file of the CA that signed its certificate (the certificate names 127.0.0.1)
//	KINGRES_TEST_CDC_SOCKET        the unix socket whose connections are runners
//	KINGRES_TEST_CDC_CUTOVER       1: the life goes on to the cutover and the finish
func dbzKindEnv(t *testing.T, kind string) (ctr string, port int, ca []byte) {
	t.Helper()
	ctr, p, caFile := os.Getenv("KINGRES_TEST_"+kind+"_CONTAINER"), os.Getenv("KINGRES_TEST_"+kind+"_PORT"), os.Getenv("KINGRES_TEST_"+kind+"_CA")
	if ctr == "" || p == "" || caFile == "" || os.Getenv("KINGRES_TEST_CDC_SOCKET") == "" {
		t.Skip("needs the " + kind + " container and the runner socket of the trial script")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	port, _ = strconv.Atoi(p)
	return ctr, port, ca
}

func TestCdcMirrorSQLServerEndToEnd(t *testing.T) {
	ctr, port, ca := dbzKindEnv(t, "MSSQL")
	orders := "WITH n AS (SELECT TOP %d ROW_NUMBER() OVER (ORDER BY (SELECT NULL)) AS n FROM sys.all_objects a CROSS JOIN sys.all_objects b) " +
		"INSERT INTO src.orders SELECT %s, n %% 7, CONCAT('%s', %s), (%s + 100) / %s, %s FROM n;"
	cdc := func(tb string) string {
		return "EXEC sys.sp_cdc_enable_table @source_schema = N'src', @source_name = N'" + tb + "', @role_name = N'cdc_reader', @supports_net_changes = 0;"
	}
	e := &dbzEngine{
		name: "sqlserver", kind: "sqlserver", afterStream: true, host: "localhost" /* the SQL Server driver checks the names of the certificate, not its IP entries */, port: port, database: "src", user: "dbz", pass: "Dbz-Test-1!", ca: ca, schema: "src",
		tn:  func(s string) string { return s },
		run: dockerSQL(ctr, "SET NOCOUNT ON;\n", "\nGO\n", "/opt/mssql-tools18/bin/sqlcmd", "-C", "-S", "localhost", "-U", "sa", "-P", "Kingres-Test-1!", "-d", "src", "-h", "-1", "-W", "-b"),
		ddl: []string{
			"CREATE TABLE src.orders (id BIGINT PRIMARY KEY, tenant INT NOT NULL, v VARCHAR(100), amount DECIMAL(12,2), born DATETIME2(6));" +
				"CREATE TABLE src.refs (id INT PRIMARY KEY, v VARCHAR(50));" +
				"CREATE TABLE src.notes (id INT PRIMARY KEY, body VARCHAR(500));" +
				"CREATE SEQUENCE src.sx AS INT START WITH 1; CREATE SEQUENCE src.[s-x] AS INT START WITH 1; " +
				"CREATE TABLE src.items (id INT IDENTITY(1,1) PRIMARY KEY, ref_id INT NOT NULL, label VARCHAR(30), " +
				// the column defaults of issue 121
				"qty INT NOT NULL DEFAULT 5, state VARCHAR(10) NULL DEFAULT 'new', flag BIT NOT NULL DEFAULT 1, made DATETIME2(3) NOT NULL DEFAULT SYSUTCDATETIME(), " +
				"localmade DATETIME2(3) NULL DEFAULT GETDATE(), code UNIQUEIDENTIFIER NULL DEFAULT NEWID(), " +
				// a datetime text that reads one way, one that depends on the session, and a default object bound to a column
				"dtok DATETIME NULL DEFAULT '20200102', dtamb DATETIME NULL DEFAULT '2020-01-02', bound INT NULL, seqx VARCHAR(20) NULL DEFAULT ('A' + CAST(NEXT VALUE FOR src.sx AS VARCHAR(10))), seqh INT NULL DEFAULT (NEXT VALUE FOR src.[s-x]), CONSTRAINT fk_items_ref FOREIGN KEY (ref_id) REFERENCES src.refs (id));",
			"EXEC('CREATE DEFAULT src.d9 AS 9'); EXEC sys.sp_bindefault 'src.d9', 'src.items.bound';",
			cdc("orders") + cdc("refs") + cdc("notes") + cdc("items")},
		seed: []string{
			fmt.Sprintf(orders, 5000, "n", "row", "n", "n", "4.0", "DATEADD(MINUTE, n, CAST('2026-01-01 00:00:00.123456' AS DATETIME2(6)))"),
			"INSERT INTO src.refs VALUES (1,'ref1'),(2,'ref2'),(3,'ref3'),(4,'ref4'),(5,'ref5'); INSERT INTO src.items (ref_id, label) VALUES (1,'a'),(2,'b'),(3,'c'),(4,'d'),(5,'e'); INSERT INTO src.items (ref_id, label, state) VALUES (1, 'snap-null', NULL); INSERT INTO src.notes VALUES (1,'n1'),(2,'n2'),(3,'n3'),(4,'n4'),(5,'n5'),(6,'n6'),(7,'n7'),(8,'n8'),(9,'n9'),(10,'n10'),(11,'n11'),(12,'n12');"},
		live1: []string{"UPDATE src.orders SET v = 'live-update' WHERE id % 10 = 0; DELETE FROM src.orders WHERE id % 97 = 0;" +
			"UPDATE src.refs SET v = 'changed' WHERE id < 3; INSERT INTO src.notes VALUES (1000, 'late'), (1001, 'later'); DELETE FROM src.notes WHERE id < 4;"},
		live2: []string{
			fmt.Sprintf(orders, 1000, "5000 + n", "live", "5000 + n", "5000 + n", "8.0", "SYSUTCDATETIME()")},
		insertNote: func(id int, body string) string {
			return fmt.Sprintf("INSERT INTO src.notes VALUES (%d, '%s');", id, body)
		},
		truncateRefused: true,
		liveItems:       "INSERT INTO src.items (ref_id, label) VALUES (2, 'live'), (3, 'live2'); INSERT INTO src.items (ref_id, label, state) VALUES (4, 'live-null', NULL); UPDATE src.items SET state = NULL WHERE label = 'live';",
		itemCount:       "SELECT COUNT(*) FROM src.items;", itemMax: "SELECT MAX(id) FROM src.items;",
		col: func(kind, name string) string {
			switch kind {
			case "i":
				return "CAST(" + name + " AS VARCHAR(20))"
			case "d":
				return "COALESCE(CONVERT(VARCHAR(40), " + name + "), '~')"
			case "t":
				return "COALESCE(CONVERT(VARCHAR(40), " + name + ", 121), '~')"
			}
			return "COALESCE(" + name + ", '~')"
		},
		concat: func(p []string) string { return "CONCAT(" + strings.Join(p, ",'|',") + ")" },
	}
	e.checkDefaults = defaultsCheck([]string{"dtok", "flag", "made", "qty", "state"}, []string{"bound", "code", "dtamb", "localmade", "seqh", "seqx"},
		"qty = 5 AND state = 'new' AND flag AND made > (now() AT TIME ZONE 'UTC') - interval '10 minutes' AND made <= (now() AT TIME ZONE 'UTC') + interval '1 minute' AND localmade IS NULL AND code IS NULL AND dtok = '2020-01-02' AND dtamb IS NULL AND bound IS NULL AND seqx IS NULL AND seqh IS NULL")
	runDbzMirrorE2E(t, e)
}

func TestCdcMirrorOracleEndToEnd(t *testing.T) {
	ctr, port, ca := dbzKindEnv(t, "ORACLE")
	pre := "SET HEADING OFF FEEDBACK OFF PAGESIZE 0 LINESIZE 4000 TRIMSPOOL ON VERIFY OFF ECHO OFF DEFINE OFF\nWHENEVER SQLERROR EXIT FAILURE\nWHENEVER OSERROR EXIT FAILURE\n"
	e := &dbzEngine{
		name: "oracle", kind: "oracle", host: "127.0.0.1", port: port, database: "FREE", container: "FREEPDB1", user: "c##dbzuser", pass: "dbzpw", ca: ca,
		ackIDs: []string{"connector_writes:oracle"}, schema: "SRC",
		tn: strings.ToUpper,
		run: func(sql string) (string, error) { // one statement to a line: sqlplus runs the first statement of a line only
			return dockerSQL(ctr, pre, "\nCOMMIT;\nEXIT\n", "sqlplus", "-S", "src/srcpw@//localhost:1521/FREEPDB1")(strings.ReplaceAll(sql, ";", ";\n"))
		},
		ddl: []string{
			"CREATE TABLE src.orders (id NUMBER(18) PRIMARY KEY, tenant NUMBER(10) NOT NULL, v VARCHAR2(100), amount NUMBER(12,2), born TIMESTAMP(6));" +
				"CREATE TABLE src.refs (id NUMBER(10) PRIMARY KEY, v VARCHAR2(50));" +
				"CREATE TABLE src.notes (id NUMBER(10) PRIMARY KEY, body VARCHAR2(500));" +
				"CREATE SEQUENCE src.\"Sq-x\";" +
				"CREATE TABLE src.items (id NUMBER(10) GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, ref_id NUMBER(10) NOT NULL, label VARCHAR2(30), qn NUMBER(10) DEFAULT src.\"Sq-x\".NEXTVAL, CONSTRAINT fk_items_ref FOREIGN KEY (ref_id) REFERENCES src.refs (id));"},
		seed: []string{
			"INSERT INTO src.orders SELECT n, MOD(n, 7), 'row' || n, (n + 100) / 4, TIMESTAMP '2026-01-01 00:00:00.123456' + NUMTODSINTERVAL(n, 'MINUTE') FROM (SELECT LEVEL AS n FROM dual CONNECT BY LEVEL <= 5000);",
			"INSERT INTO src.refs VALUES (1,'ref1'); INSERT INTO src.refs VALUES (2,'ref2'); INSERT INTO src.refs VALUES (3,'ref3'); INSERT INTO src.refs VALUES (4,'ref4'); INSERT INTO src.refs VALUES (5,'ref5');" +
				"INSERT INTO src.items (ref_id, label) SELECT LEVEL, CHR(96 + LEVEL) FROM dual CONNECT BY LEVEL <= 5;" +
				"INSERT INTO src.notes SELECT LEVEL, 'n' || LEVEL FROM dual CONNECT BY LEVEL <= 12;"},
		live1: []string{"UPDATE src.orders SET v = 'live-update' WHERE MOD(id, 10) = 0; DELETE FROM src.orders WHERE MOD(id, 97) = 0;" +
			"UPDATE src.refs SET v = 'changed' WHERE id < 3; INSERT INTO src.notes VALUES (1000, 'late'); INSERT INTO src.notes VALUES (1001, 'later'); DELETE FROM src.notes WHERE id < 4;"},
		live2: []string{"INSERT INTO src.orders SELECT 5000 + LEVEL, MOD(5000 + LEVEL, 7), 'live' || (5000 + LEVEL), (5000 + LEVEL + 100) / 8, CAST(SYSTIMESTAMP AS TIMESTAMP(6)) FROM dual CONNECT BY LEVEL <= 1000;"},
		insertNote: func(id int, body string) string {
			return fmt.Sprintf("INSERT INTO src.notes VALUES (%d, '%s');", id, body)
		},
		truncate:  "TRUNCATE TABLE src.notes;",
		liveItems: "INSERT INTO src.items (ref_id, label) VALUES (2, 'live'); INSERT INTO src.items (ref_id, label) VALUES (3, 'live2');",
		itemCount: "SELECT COUNT(*) FROM src.items;", itemMax: "SELECT MAX(id) FROM src.items;",
		col: func(kind, name string) string {
			switch kind {
			case "i":
				return "TO_CHAR(" + name + ")"
			case "d":
				return "NVL(TO_CHAR(" + name + ", 'FM99999999990.00'), '~')"
			case "t":
				return "NVL(TO_CHAR(" + name + ", 'YYYY-MM-DD HH24:MI:SS.FF6'), '~')"
			}
			return "NVL(" + name + ", '~')"
		},
		concat: func(p []string) string { return strings.Join(p, " || '|' || ") },
	}
	// a default from a quoted sequence name is not carried and is listed (issue 121)
	e.checkDefaults = func(t *testing.T, plan map[string]any, chk *pgx.Conn, newID int64) {
		t.Helper()
		if nc := fmt.Sprint(plan["notCarried"]); !strings.Contains(nc, "default of column qn") {
			t.Errorf("notCarried lacks the default of qn: %v", plan["notCarried"])
		}
		var null bool
		if err := chk.QueryRow(context.Background(), "SELECT qn IS NULL FROM src.items WHERE id = $1", newID).Scan(&null); err != nil || !null {
			t.Errorf("qn of the new row: %v %v", null, err)
		}
	}
	runDbzMirrorE2E(t, e)
}

func TestCdcMirrorDb2EndToEnd(t *testing.T) {
	ctr, port, ca := dbzKindEnv(t, "DB2")
	nums := func(n int) string {
		return fmt.Sprintf("(SELECT ROW_NUMBER() OVER () AS N FROM SYSCAT.COLUMNS A, SYSCAT.COLUMNS B FETCH FIRST %d ROWS ONLY) T", n)
	}
	register := func(tb string) string { return "CALL ASNCDC.ADDTABLE('SRC', '" + tb + "');" }
	const hbTable = "SRC.KINGRES_HB"
	db2run := dockerSQLAs("db2inst1", ctr, "", "\n", "bash", "-c", `. ~/sqllib/db2profile; export DB2CODEPAGE=1208; db2 connect to SRC >/dev/null || exit 9; db2 -x -t -f /dev/stdin; rc=$?; [ $rc -ge 4 ] && exit $rc; exit 0`)
	e := &dbzEngine{
		name: "db2", kind: "db2", afterStream: true, host: "127.0.0.1", port: port, database: "SRC", user: "db2inst1", pass: "Kingres-Test-1", ca: ca,
		ackIDs: []string{"truncate_not_visible:db2", "connector_writes:db2", ":codepage" /* the trial database is not Unicode and its data is ASCII */}, schema: "SRC", quiet: true,
		// the heartbeat table (P25-19): the DBA's table with capture on, named in the options of the mirror; two more tables the preflight must refuse
		mirrorOptions:     map[string]any{"heartbeatTable": hbTable, "heartbeatTableSeconds": 3},
		heartbeatRefusals: [][2]string{{"SRC.NO_SUCH_HB", "source_not_ready:heartbeat_table_missing"}, {"SRC.HB_NOCAP", "source_not_ready:heartbeat_table_not_captured"}},
		tn:                strings.ToUpper,
		run: func(sql string) (string, error) { // one statement per line for the CLP
			return db2run(strings.ReplaceAll(sql, ";", ";\n"))
		},
		ddl: []string{
			"CREATE TABLE SRC.ORDERS (ID BIGINT NOT NULL PRIMARY KEY, TENANT INTEGER NOT NULL, V VARCHAR(100), AMOUNT DECIMAL(12,2), BORN TIMESTAMP(6));" +
				"CREATE TABLE SRC.REFS (ID INTEGER NOT NULL PRIMARY KEY, V VARCHAR(50));" +
				"CREATE TABLE SRC.NOTES (ID INTEGER NOT NULL PRIMARY KEY, BODY VARCHAR(500));" +
				"CREATE TABLE SRC.ITEMS (ID INTEGER NOT NULL GENERATED BY DEFAULT AS IDENTITY (START WITH 1, INCREMENT BY 1), REF_ID INTEGER NOT NULL, LABEL VARCHAR(30), PRIMARY KEY (ID), CONSTRAINT FK_ITEMS_REF FOREIGN KEY (REF_ID) REFERENCES SRC.REFS (ID));",
			cdcstore.HeartbeatCreateDDL(hbTable) + cdcstore.HeartbeatSeedDDL(hbTable) + "CREATE TABLE SRC.HB_NOCAP (ID INTEGER NOT NULL PRIMARY KEY, TS TIMESTAMP NOT NULL);INSERT INTO SRC.HB_NOCAP VALUES (1, CURRENT TIMESTAMP);",
			register("ORDERS") + register("REFS") + register("NOTES") + register("ITEMS") + cdcstore.HeartbeatCaptureDDL(hbTable)},
		afterDDL: func(t *testing.T) { time.Sleep(40 * time.Second) },
		seed: []string{
			"INSERT INTO SRC.ORDERS SELECT N, MOD(N, 7), 'row' || RTRIM(CHAR(N)), (N + 100) / 4.0, TIMESTAMP('2026-01-01-00.00.00.123456') + N MINUTES FROM " + nums(5000) + ";",
			"INSERT INTO SRC.REFS VALUES (1,'ref1'),(2,'ref2'),(3,'ref3'),(4,'ref4'),(5,'ref5'); INSERT INTO SRC.ITEMS (REF_ID, LABEL) VALUES (1,'a'),(2,'b'),(3,'c'),(4,'d'),(5,'e'); " +
				"INSERT INTO SRC.NOTES SELECT N, 'n' || RTRIM(CHAR(N)) FROM " + nums(12) + ";"},
		live1: []string{"UPDATE SRC.ORDERS SET V = 'live-update' WHERE MOD(ID, 10) = 0; DELETE FROM SRC.ORDERS WHERE MOD(ID, 97) = 0;" +
			"UPDATE SRC.REFS SET V = 'changed' WHERE ID < 3; INSERT INTO SRC.NOTES VALUES (1000, 'late'), (1001, 'later'); DELETE FROM SRC.NOTES WHERE ID < 4;"},
		live2: []string{"INSERT INTO SRC.ORDERS SELECT 5000 + N, MOD(5000 + N, 7), 'live' || RTRIM(CHAR(5000 + N)), (5000 + N + 100) / 8.0, CURRENT TIMESTAMP FROM " + nums(1000) + ";"},
		insertNote: func(id int, body string) string {
			return fmt.Sprintf("INSERT INTO SRC.NOTES VALUES (%d, '%s');", id, body)
		},
		liveItems: "INSERT INTO SRC.ITEMS (REF_ID, LABEL) VALUES (2, 'live'), (3, 'live2');",
		itemCount: "SELECT COUNT(*) FROM SRC.ITEMS;", itemMax: "SELECT MAX(ID) FROM SRC.ITEMS;",
		col: func(kind, name string) string {
			switch kind {
			case "i":
				return "TRIM(CAST(" + name + " AS VARCHAR(20)))"
			case "d":
				return "COALESCE(TRIM(CAST(" + name + " AS VARCHAR(30))), '~')"
			case "t":
				return "COALESCE(VARCHAR_FORMAT(" + name + ", 'YYYY-MM-DD HH24:MI:SS.NNNNNN'), '~')"
			}
			return "COALESCE(" + name + ", '~')"
		},
		concat: func(p []string) string { return strings.Join(p, " || '|' || ") },
	}
	runDbzMirrorE2E(t, e)
}
