// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdccutover

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmap"
)

// The read-only queries that the observer runs on a source for the cutover (design section 6 (b), (d), (e)). Every text is a single read statement with no parameter of
// the administrator in it; a table is passed to the observer by the bind parameters it is given, never spliced.
//
// STATUS: the texts of PostgreSQL are run by the tests of this tree (X17, X18 on both majors, see the cluster tests). The texts of MySQL, MariaDB, SQL Server, Oracle and
// DB2 are the writer's reading of each catalog and have NOT been run against an engine: each is marked [Needs verification] by its trial (X2, X3, X4, X6, X17, X18) and a
// trial that contradicts one corrects it here.

// ErrNoHead is returned for a kind whose head has no read-only query yet (DB2, trial X6): the kind uses the quiet-window fallback.
var ErrNoHead = errors.New("no read-only head query for this kind (trial X6): use the quiet-window fallback")

// HeadMode distinguishes the heads of MySQL.
type HeadMode string

// The modes of MySQL.
const (
	HeadGTID   HeadMode = "gtid"
	HeadNoGTID HeadMode = "file_position"
)

// HeadQuery is the read-only query of the source's head P, read once after the confirmation. mysqlMajorMinor is 80 for 8.0 and 84 for 8.4 (SHOW BINARY LOG STATUS exists
// from 8.4; SHOW MASTER STATUS is removed there).
func HeadQuery(kind cdcmap.Kind, mode HeadMode, mysqlMajorMinor int) (string, error) {
	switch kind {
	case cdcmap.Postgres:
		return "SELECT pg_current_wal_flush_lsn()::text", nil
	case cdcmap.MySQL:
		if mode == HeadNoGTID {
			if mysqlMajorMinor >= 84 {
				return "SHOW BINARY LOG STATUS", nil
			}
			return "SHOW MASTER STATUS", nil
		}
		return "SELECT @@global.gtid_executed", nil
	case cdcmap.MariaDB:
		return "SELECT @@global.gtid_binlog_pos", nil // [Needs verification] X3
	case cdcmap.SQLServer:
		return "SELECT log_end_lsn FROM sys.dm_db_log_stats(DB_ID())", nil // [Needs verification] X2
	case cdcmap.Oracle:
		return "SELECT current_scn FROM v$database", nil // [Needs verification] X4
	case cdcmap.DB2:
		return "", ErrNoHead
	}
	return "", fmt.Errorf("unknown kind %q", string(kind))
}

// OpenWritersQuery lists the transactions of the source that began before the head and are still open, for the plan and the proof (section 6 (b)); "" where the kind has
// no such view (the quiet window is then the only proof, and the plan says so).
func OpenWritersQuery(kind cdcmap.Kind) string {
	switch kind {
	case cdcmap.Postgres:
		return "SELECT pid, backend_xid::text FROM pg_stat_activity WHERE backend_xid IS NOT NULL AND pid <> pg_backend_pid()"
	case cdcmap.MySQL, cdcmap.MariaDB:
		return "SELECT trx_id, trx_started FROM information_schema.INNODB_TRX WHERE trx_rows_modified > 0"
	case cdcmap.SQLServer:
		return "SELECT transaction_id, database_transaction_begin_time FROM sys.dm_tran_database_transactions WHERE database_id = DB_ID() AND database_transaction_log_record_count > 0"
	case cdcmap.Oracle:
		return "SELECT xid, start_scn FROM v$transaction"
	}
	return ""
}

// SequenceQuery reads the identity and sequence values of the source (section 6 (d)): one row per value, columns (name, value, is_next). The statement needs no
// parameter; the plan filters the rows to the mirrored tables. [Needs verification] X17 for every kind but PostgreSQL.
func SequenceQuery(kind cdcmap.Kind) string {
	switch kind {
	case cdcmap.Postgres:
		return "SELECT format('%I.%I', schemaname, sequencename), last_value, false FROM pg_sequences"
	case cdcmap.MySQL, cdcmap.MariaDB:
		// session variable information_schema_stats_expiry = 0 is set by the observer first (MySQL 8); MariaDB sequences are read with SELECT next_not_cached_value
		return "SELECT CONCAT(TABLE_SCHEMA, '.', TABLE_NAME), AUTO_INCREMENT, 1 FROM information_schema.TABLES WHERE AUTO_INCREMENT IS NOT NULL"
	case cdcmap.SQLServer:
		return "SELECT s.name + '.' + t.name + '.' + c.name, CAST(c.last_value AS bigint), 0 FROM sys.identity_columns c JOIN sys.tables t ON t.object_id = c.object_id JOIN sys.schemas s ON s.schema_id = t.schema_id"
	case cdcmap.Oracle:
		return "SELECT i.owner || '.' || i.table_name || '.' || i.column_name, q.last_number, 1 FROM all_tab_identity_cols i JOIN all_sequences q ON q.sequence_owner = i.owner AND q.sequence_name = i.sequence_name"
	case cdcmap.DB2:
		return "SELECT TABSCHEMA || '.' || TABNAME || '.' || COLNAME, NEXTCACHEFIRSTVALUE, 1 FROM SYSCAT.COLIDENTATTRIBUTES"
	}
	return ""
}

// FKQuery reads the foreign keys of the source (section 6 (e)): one row per constraint column, (constraint, table, column, ref table, ref column, delete rule, update
// rule, enforced). [Needs verification] X18 for every kind but PostgreSQL.
func FKQuery(kind cdcmap.Kind) string {
	switch kind {
	case cdcmap.Postgres:
		return "SELECT con.conname, con.conrelid::regclass::text, a.attname, con.confrelid::regclass::text, fa.attname, con.confdeltype::text, con.confupdtype::text, con.convalidated FROM pg_constraint con CROSS JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS k(attnum, fattnum, ord) JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum JOIN pg_attribute fa ON fa.attrelid = con.confrelid AND fa.attnum = k.fattnum WHERE con.contype = 'f' ORDER BY con.conname, k.ord"
	case cdcmap.MySQL, cdcmap.MariaDB:
		return "SELECT k.CONSTRAINT_NAME, CONCAT(k.TABLE_SCHEMA, '.', k.TABLE_NAME), k.COLUMN_NAME, CONCAT(k.REFERENCED_TABLE_SCHEMA, '.', k.REFERENCED_TABLE_NAME), k.REFERENCED_COLUMN_NAME, r.DELETE_RULE, r.UPDATE_RULE, 1 FROM information_schema.KEY_COLUMN_USAGE k JOIN information_schema.REFERENTIAL_CONSTRAINTS r ON r.CONSTRAINT_SCHEMA = k.CONSTRAINT_SCHEMA AND r.CONSTRAINT_NAME = k.CONSTRAINT_NAME WHERE k.REFERENCED_TABLE_NAME IS NOT NULL ORDER BY k.CONSTRAINT_NAME, k.ORDINAL_POSITION"
	case cdcmap.SQLServer:
		return "SELECT f.name, OBJECT_SCHEMA_NAME(f.parent_object_id) + '.' + OBJECT_NAME(f.parent_object_id), pc.name, OBJECT_SCHEMA_NAME(f.referenced_object_id) + '.' + OBJECT_NAME(f.referenced_object_id), rc.name, f.delete_referential_action_desc, f.update_referential_action_desc, CASE WHEN f.is_disabled = 0 AND f.is_not_trusted = 0 THEN 1 ELSE 0 END FROM sys.foreign_keys f JOIN sys.foreign_key_columns fc ON fc.constraint_object_id = f.object_id JOIN sys.columns pc ON pc.object_id = fc.parent_object_id AND pc.column_id = fc.parent_column_id JOIN sys.columns rc ON rc.object_id = fc.referenced_object_id AND rc.column_id = fc.referenced_column_id ORDER BY f.name, fc.constraint_column_id"
	case cdcmap.Oracle:
		return "SELECT c.constraint_name, c.owner || '.' || c.table_name, cc.column_name, r.owner || '.' || r.table_name, rc.column_name, c.delete_rule, 'NO ACTION', CASE WHEN c.status = 'ENABLED' AND c.validated = 'VALIDATED' THEN 1 ELSE 0 END FROM all_constraints c JOIN all_cons_columns cc ON cc.owner = c.owner AND cc.constraint_name = c.constraint_name JOIN all_constraints r ON r.owner = c.r_owner AND r.constraint_name = c.r_constraint_name JOIN all_cons_columns rc ON rc.owner = r.owner AND rc.constraint_name = r.constraint_name AND rc.position = cc.position WHERE c.constraint_type = 'R' ORDER BY c.constraint_name, cc.position"
	case cdcmap.DB2:
		return "SELECT r.CONSTNAME, r.TABSCHEMA || '.' || r.TABNAME, k.COLNAME, r.REFTABSCHEMA || '.' || r.REFTABNAME, rk.COLNAME, r.DELETERULE, r.UPDATERULE, 1 FROM SYSCAT.REFERENCES r JOIN SYSCAT.KEYCOLUSE k ON k.CONSTNAME = r.CONSTNAME AND k.TABSCHEMA = r.TABSCHEMA AND k.TABNAME = r.TABNAME JOIN SYSCAT.KEYCOLUSE rk ON rk.CONSTNAME = r.REFKEYNAME AND rk.TABSCHEMA = r.REFTABSCHEMA AND rk.TABNAME = r.REFTABNAME AND rk.COLSEQ = k.COLSEQ ORDER BY r.CONSTNAME, k.COLSEQ"
	}
	return ""
}

// forbidden are the words that make a statement a write or a change of the source's state. A read-only query of this package contains none of them as a word (rule C20,
// trial X9).
var forbidden = regexp.MustCompile(`(?i)\b(insert|update|delete|merge|drop|alter|create|truncate|grant|revoke|exec|execute|call|set|into|lock|begin|commit|rollback|pg_logical_emit_message|pg_create_logical_replication_slot|pg_drop_replication_slot)\b`)

// IsReadOnly reports whether the text is one read statement: it starts with SELECT, SHOW or WITH, has no second statement and no word of a write.
func IsReadOnly(q string) bool {
	t := strings.TrimSpace(q)
	u := strings.ToUpper(t)
	if !(strings.HasPrefix(u, "SELECT ") || strings.HasPrefix(u, "SHOW ")) {
		return false
	}
	if strings.Contains(t, ";") {
		return false
	}
	// string literals are removed before the words are looked for
	stripped := regexp.MustCompile(`'[^']*'`).ReplaceAllString(t, "''")
	return !forbidden.MatchString(stripped)
}
