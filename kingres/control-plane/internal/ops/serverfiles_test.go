// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import "testing"

func TestWorkbenchRefusesServerFileNames(t *testing.T) {
	refused := []string{
		"SELECT * FROM pg_hba_file_rules",
		"select * from pg_catalog.pg_hba_file_rules",
		`SELECT * FROM "pg_hba_file_rules"`,
		"SELECT pg_read_file('/etc/kingres/krb5.keytab')",
		"SELECT pg_read_binary_file('x')",
		"SELECT * FROM pg_ls_dir('/')",
		"SELECT * FROM pg_ls_waldir()",
		"SELECT pg_stat_file('x')",
		"SELECT * FROM pg_file_settings",
		"SELECT * FROM pg_ident_file_mappings",
		"SELECT * FROM pg_shadow",
		"SELECT rolpassword FROM pg_authid",
		"SELECT lo_import('/etc/passwd')",
		"SELECT 'pg_read_file'::regproc",
		"SELECT 1 /* a comment */ ; SELECT\npg_read_file('x')",
		"SELECT PG_READ_FILE('x')",
	}
	for _, q := range refused {
		if refuseServerFiles(q) == nil {
			t.Errorf("accepted: %q", q)
		}
	}
	accepted := []string{
		"SELECT 1",
		"SELECT * FROM pg_stat_activity",
		"SELECT * FROM my_pg_read_file_log",
		"SELECT pg_read_files_count FROM t",
		"SELECT 1 -- pg_hba_file_rules in a comment",
		"SELECT 1 /* pg_read_file */",
		"SELECT * FROM pg_roles",
	}
	for _, q := range accepted {
		if err := refuseServerFiles(q); err != nil {
			t.Errorf("refused: %q (%v)", q, err)
		}
	}
}
