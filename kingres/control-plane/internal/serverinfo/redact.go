// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package serverinfo

import "regexp"

// bindPasswordRE finds the value of the option ldapbindpasswd in a text that quotes a line of pg_hba.conf: PostgreSQL repeats the matching line in the DETAIL of
// a failed login ("Connection matched file ... line N: ..."), and the rule of a search-and-bind LDAP login holds the stored bind password. The value is quoted
// ("secret", a quote inside it doubled), quoted with the quotes escaped (\"secret\"), cut at the end of the line, or a bare word.
var bindPasswordRE = regexp.MustCompile(`(?i)(ldapbindpasswd\s*=\s*)(?:""(?:[^"]|"[^"])*""|\\"(?:[^\\]|\\[^"])*\\"|"(?:[^"]|"")*"|".*$|[^\s"\\]+)`)

// RedactedValue replaces a redacted value.
const RedactedValue = "[redacted]"

// Redact removes the value of ldapbindpasswd from a log message. It is defence in depth for the log readers and exporters of kingresd: the stored bind password
// never needs to reach a log (the rules read it from the sealed store of the server), but a line of the PostgreSQL log can quote a rule, and a reader of the
// log must not be the way the password leaves the server. It does not fix the storage of the password in pg_hba.conf.
func Redact(msg string) string {
	return bindPasswordRE.ReplaceAllString(msg, "${1}"+RedactedValue)
}
