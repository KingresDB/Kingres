// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"regexp"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The workbench refuses a statement that names a view or a function that shows the files of the server or the access rules (belt and braces, decided
// 2026-12-01 under the owner's standing rule, phase 16 design 4.3a A.11). The real protection is that the workbench refuses a role that may read server files
// (refuseDangerousRole): these names would give such a role what it lacks only by a mistake of the grants. The access file can hold the bind password of an LDAP rule
// (decision R-P16-1), and pg_hba_file_rules shows it to a superuser. The check is lexical and conservative: it looks at the whole text, comments removed, strings and
// quoted names included, so a name in a quote or a cast to regproc is refused too. It cannot stop a name that is built at run time; it is not the first line of defence.
var serverFileNames = regexp.MustCompile(`(?:^|[^a-z0-9_$])(pg_hba_file_rules|pg_ident_file_mappings|pg_file_settings|pg_read_file|pg_read_binary_file|pg_stat_file|pg_ls_[a-z_]+|pg_shadow|pg_authid|pg_ident_file|pg_hba_file|lo_import|lo_export)(?:[^a-z0-9_$]|$)`)

// refuseServerFiles returns a refusal when the statement names one of them.
func refuseServerFiles(sql string) error {
	if m := serverFileNames.FindStringSubmatch(strings.ToLower(stripComments(sql))); m != nil {
		return problem.New(problem.Unprocessable, "This statement names "+m[1]+", which shows the files or the access rules of the server; the workbench does not run it. Use the console pages or the command line for what you need.")
	}
	return nil
}

// stripComments removes -- and /* */ comments (a nested block comment is handled as PostgreSQL does).
func stripComments(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		switch {
		case strings.HasPrefix(s[i:], "--"):
			j := strings.IndexByte(s[i:], '\n')
			if j < 0 {
				return b.String()
			}
			i += j
		case strings.HasPrefix(s[i:], "/*"):
			depth := 1
			i += 2
			for i < len(s) && depth > 0 {
				switch {
				case strings.HasPrefix(s[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(s[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
			b.WriteByte(' ')
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}
