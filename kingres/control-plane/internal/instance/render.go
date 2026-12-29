// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"errors"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
)

// ErrInvalid is wrapped by validation errors of this package.
var ErrInvalid = errors.New("invalid instance input")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// HBARule is one rule of the managed part of pg_hba.conf.
type HBARule struct {
	// Type is host, hostssl, hostnossl or hostgssenc.
	Type string
	// Databases and Users are names or the single word "all".
	Databases, Users []string
	// Address is a CIDR or "all".
	Address string
	// Method is scram-sha-256, cert, reject, gss, ldap or pam.
	Method string
	// Map is the pg_ident.conf map of a cert rule (optional).
	Map string
	// Options are the options of a gss or ldap rule (nil for the other methods).
	Options *HBAOptions
}

// KeytabFile is the path of the Kerberos keytab on every server (phase 16, section 4.2): owner root, group of the service, mode 0640.
const KeytabFile = "/etc/kingres/krb5.keytab"

// IdentMap is the name of the pg_ident.conf map used for proxy connections.
const IdentMap = "kingres_proxy"

// ServiceRole is the role kingresd itself uses. Its rules are written first
// and cannot be removed or overridden by managed rules.
const ServiceRole = "kingresd"

// hbaName renders a database or role name: the keyword all as it is, any
// other name quoted. Characters that pg_hba.conf cannot carry are refused.
func hbaName(n string) (string, error) {
	if n == "all" {
		return "all", nil
	}
	if n == "" || len(n) > 63 || !utf8.ValidString(n) {
		return "", invalid("name %q has a bad length or is not UTF-8", trunc(n))
	}
	for _, r := range n {
		if r < 0x21 || r == 0x7f || r == '"' || r == ',' || r == '#' || r == '\\' || (r >= 0x80 && r <= 0x9f) {
			return "", invalid("name %q contains a character that pg_hba.conf cannot carry", trunc(n))
		}
	}
	if n[0] == '@' || n[0] == '+' {
		return "", invalid("name %q must not start with @ or +", trunc(n))
	}
	return `"` + n + `"`, nil
}

func trunc(s string) string {
	if len(s) > 30 {
		return s[:30] + "..."
	}
	return s
}

func hbaList(names []string) (string, error) {
	if len(names) == 0 {
		return "", invalid("a rule needs at least one name")
	}
	parts := make([]string, len(names))
	for i, n := range names {
		q, err := hbaName(n)
		if err != nil {
			return "", err
		}
		parts[i] = q
	}
	return strings.Join(parts, ","), nil
}

// RenderHBA renders the whole pg_hba.conf: the fixed rules for the service
// role first, then the managed rules in order, then a final rejection of
// everything else (also PostgreSQL's behavior, but explicit). When tlsRequired
// is set, plain host rules are refused.
func RenderHBA(rules []HBARule, tlsRequired bool) (string, error) {
	return RenderHBAWithNodes(rules, tlsRequired, NodeTrust{})
}

// RenderHBAWithNodes is RenderHBA with the certificate rules for the other
// servers of the cluster (design D3) in front of everything else.
func RenderHBAWithNodes(rules []HBARule, tlsRequired bool, nodes NodeTrust) (string, error) {
	return RenderHBAForBuild(rules, tlsRequired, nodes, nil)
}

// RenderHBAForBuild is RenderHBAWithNodes for an installation with the given options: a rule whose method the build lacks is written as a reject rule
// with the same type, databases, users and address (phase 16, section 4.1: the server does not start with the line, and a rule that is left out would
// let a later rule admit the users). caps nil means that the build has every method (the validation of a request, which is not for one server).
func RenderHBAForBuild(rules []HBARule, tlsRequired bool, nodes NodeTrust, caps *BuildOptions) (string, error) {
	return RenderHBAForBuildSecrets(rules, tlsRequired, nodes, caps, nil)
}

// RenderHBAForBuildSecrets is RenderHBAForBuild for a server that holds stored bind passwords: res gives, for a reference, the canonical tuple and the password of the
// ACTIVE slot of this server. A rule whose secret is missing, unreadable, of another tuple or not writable is written as a reject line for the same type, databases,
// users and address, never with an empty or a placeholder password (design 4.3a A.2). res nil is the validation of a request: no password is written.
func RenderHBAForBuildSecrets(rules []HBARule, tlsRequired bool, nodes NodeTrust, caps *BuildOptions, res SecretResolver) (string, error) {
	return RenderHBAForBuildPolicy(rules, tlsRequired, nodes, caps, RenderPolicy{Secrets: res})
}

// RenderPolicy is what a server knows at render time besides the rules (phase 16, design 4.3a A.2 and A.9): the secrets of its own store, and whether the LDAP client
// library of this server verifies the certificate of the directory. The zero value is the validation of a request: no password is written and nothing is rejected.
type RenderPolicy struct {
	// Secrets resolves bindPasswordRef from the ACTIVE slot of this server (nil: no password is written).
	Secrets SecretResolver
	// LdapUnverified makes every ldap rule a reject line: a rule that sends the password of the user (a simple bind, an anonymous search) or of the service account
	// over a connection whose certificate is not verified is a channel without authentication. A check that could not be completed counts as unverified.
	LdapUnverified bool
	// Real marks the render of a file that a server will use (m.policy()), as opposed to the validation of a request (the zero value). On a real write a rule with
	// a bind DN and no resolver of secrets must not become a bind without a password (an unauthenticated bind that a directory may accept as anonymous): it is a
	// reject line, like a rule whose stored password is missing.
	Real bool
	// Transfer is the set of rules of the outgoing live transfers of phase 24 (their lines are written after the rules of the nodes and of the service role and
	// before the rules of the administrator, so that a general reject earlier in the administrator's list cannot silently stop a transfer that the administrator
	// started, and so that a transfer rule can match nothing but its own role and database). The zero value writes no line.
	Transfer TransferRules
	// HookReady says whether this server can turn a reference into a password at login: the library kingres_ldap_password is in its installation (nil: yes). When
	// it is not, a rule that names a stored password is a reject line, like a rule whose secret is missing: the reference would reach the directory as a password.
	HookReady func() bool
}

// RenderHBAFull is RenderHBAForBuild with the rules of the outgoing live transfers (phase 24); with no transfer rule the text is that of RenderHBAWithNodes.
func RenderHBAFull(rules []HBARule, tlsRequired bool, nodes NodeTrust, transfer TransferRules) (string, error) {
	return RenderHBAForBuildPolicy(rules, tlsRequired, nodes, nil, RenderPolicy{Transfer: transfer})
}

// RenderHBAForBuildPolicy is RenderHBAForBuildSecrets with the policy of the server.
func RenderHBAForBuildPolicy(rules []HBARule, tlsRequired bool, nodes NodeTrust, caps *BuildOptions, pol RenderPolicy) (string, error) {
	res := withHookReady(pol.Secrets, pol.HookReady)
	if err := nodes.Validate(); err != nil {
		return "", err
	}
	if err := pol.Transfer.Validate(); err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.WriteString("# Generated by kingresd. Do not edit: changes are overwritten.\n")
	sb.WriteString("# TYPE  DATABASE  USER  ADDRESS  METHOD\n")
	sb.WriteString(nodes.hbaBlock())
	fmt.Fprintf(&sb, "local   all  %s  scram-sha-256\n", ServiceRole)
	fmt.Fprintf(&sb, "host    all  %s  127.0.0.1/32  scram-sha-256\n", ServiceRole)
	fmt.Fprintf(&sb, "host    all  %s  ::1/128  scram-sha-256\n", ServiceRole)
	// Roles that signed in are mapped to the operating system user of
	// kingresd (pg_ident.conf, see Manager.WriteIdent) so that kingresd can
	// open connections as them over the unix socket without their password.
	sb.WriteString(pol.Transfer.closedLines())
	fmt.Fprintf(&sb, "local   all  all  peer map=%s\n", IdentMap)
	sb.WriteString(pol.Transfer.hbaLines())
	for i, r := range rules {
		line, err := renderRuleWith(r, tlsRequired, res)
		if err == nil && pol.LdapUnverified && r.Method == "ldap" {
			f := strings.Fields(line)
			line = f[0] + " " + f[1] + " " + f[2] + " " + f[3] + " reject # " + RejectTLSMarker
		}
		if errors.Is(err, errSecretUnavailable) || (err == nil && pol.Real && res == nil && r.Method == "ldap" && r.Options != nil && r.Options.BindDN != "") {
			as := r
			as.Method, as.Options = "reject", nil
			base, berr := renderRule(as, tlsRequired)
			if berr != nil {
				return "", fmt.Errorf("rule %d: %w", i+1, berr)
			}
			f := strings.Fields(base)
			line, err = f[0]+" "+f[1]+" "+f[2]+" "+f[3]+" reject # "+RejectSecretMarker, nil
		}
		if err != nil {
			return "", fmt.Errorf("rule %d: %w", i+1, err)
		}
		if caps != nil && ExternalMethod(r.Method) && !caps.HasMethod(r.Method) {
			f := strings.Fields(line)
			line = rejectLine(f[0], f[1], f[2], f[3], r.Method)
		}
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	// The guard of the file: whatever a rule holds, a bind password in the file is only a reference of the library (never a clear password), and none while the gate is
	// closed (secretstore/gate.go).
	if err := checkBindPasswords(sb.String()); err != nil {
		return "", err
	}
	return sb.String(), nil
}

// The comments of the reject lines that a server writes for a rule it cannot use (the text of a line is what the next check reads).
const (
	RejectSecretMarker = "kingresd: the stored bind password of this rule is not usable on this server"
	RejectTLSMarker    = "kingresd: the TLS of the directory is not verified on this server"
)

func renderRule(r HBARule, tlsRequired bool) (string, error) {
	return renderRuleWith(r, tlsRequired, nil)
}

func renderRuleWith(r HBARule, tlsRequired bool, res SecretResolver) (string, error) {
	if err := ruleType(r.Type, r.Method, tlsRequired); err != nil {
		return "", err
	}
	switch r.Method {
	case "scram-sha-256", "reject", "gss", "ldap", "pam":
	case "cert":
		if r.Type != "hostssl" {
			return "", invalid("method cert needs type hostssl")
		}
	default:
		return "", invalid("unknown method %q", trunc(r.Method))
	}
	dbs, err := hbaList(r.Databases)
	if err != nil {
		return "", err
	}
	users, err := hbaList(r.Users)
	if err != nil {
		return "", err
	}
	addr := r.Address
	if addr != "all" {
		p, err := netip.ParsePrefix(addr)
		if err != nil {
			return "", invalid("address %q is not a CIDR network or all", trunc(addr))
		}
		addr = p.String() // canonical text, no zone, no surprises
	}
	opts, err := methodOptions(r.Method, r.Options, res)
	if err != nil {
		return "", err
	}
	// A simple bind puts the name of the user into the DN of the bind (prefix + name + suffix): the roles must be named one by one, so that a role made later by
	// SQL with a name that changes the DN (a comma, an equals sign) can never be matched by the rule (review of 2026-12-03: "all", +group and @file match roles
	// that nobody looked at).
	if r.Method == "ldap" && r.Options != nil && (r.Options.Prefix != "" || r.Options.Suffix != "") {
		for _, u := range r.Users {
			if u == "all" || strings.HasPrefix(u, "+") || strings.HasPrefix(u, "@") {
				return "", invalid("an ldap rule with a simple bind (prefix and suffix) must name its roles one by one, not all, a group or a file: the name of the role is put into the DN")
			}
		}
	}
	line := fmt.Sprintf("%-9s %s %s %s %s", r.Type, dbs, users, addr, r.Method) + opts
	if r.Map != "" {
		if r.Method != "cert" || !identMapRE.MatchString(r.Map) {
			return "", invalid("map %q is only valid for the cert method and must be a plain name", trunc(r.Map))
		}
		line += " map=" + r.Map
	}
	return line, nil
}

// confValue quotes a value for postgresql.conf. Newlines and NUL cannot be
// represented and are refused.
func confValue(v string) (string, error) {
	if !utf8.ValidString(v) || strings.ContainsAny(v, "\x00\r\n") {
		return "", invalid("configuration value contains a newline, NUL or invalid UTF-8")
	}
	v = strings.ReplaceAll(v, `\`, `\\`)
	v = strings.ReplaceAll(v, `'`, `''`)
	return "'" + v + "'", nil
}

// ManagedSettings are the settings kingresd writes into the managed include
// file (design D3).
type ManagedSettings struct {
	// Port is the TCP port, 1024 to 65535.
	Port int
	// ListenAddresses is the listen_addresses value; "localhost" when empty.
	ListenAddresses string
	// SocketDir is unix_socket_directories.
	SocketDir string
	// ClusterName appears in process titles and logs.
	ClusterName string
	// TLSCertFile and TLSKeyFile turn ssl on when both are set; absolute paths.
	TLSCertFile, TLSKeyFile string
	// TLSCAFile makes the instance verify client certificates against the
	// cluster CA (ssl_ca_file) and TLSCRLFile is the revocation list
	// (ssl_crl_file); both optional.
	TLSCAFile, TLSCRLFile string
	// NodeConninfo is the value of kingres_shard.node_conninfo (see
	// NodeConninfo); empty leaves the setting unset.
	NodeConninfo string
	// MaxConnections defaults to 100.
	MaxConnections int
	// MemoryMegabytes is the memory quota of the server this instance belongs to
	// (0: unknown). When it is set, shared_buffers, effective_cache_size and
	// maintenance_work_mem are derived from it (MemorySettings) unless Extra
	// names them.
	MemoryMegabytes int
	// MemoryShareMB is the share of this instance (phase 20, design section 13): when it is set the instance derives its memory from it instead
	// of from the quota, so that the instances of one server divide the memory. Empty (every instance of every existing server) is 0.2.0's
	// behaviour byte for byte. Never copied to an instance made later.
	MemoryShareMB int `json:",omitempty"`
	// Profile is the memory profile of the server ("" is balanced) and Custom the ratios of the profile custom.
	Profile Profile       `json:",omitempty"`
	Custom  *CustomRatios `json:",omitempty"`
	// Staged is a memory change that waits for a restart an administrator starts (design section 13, "The apply"). It changes nothing in
	// kingres-managed.conf and nothing in a running instance.
	Staged *StagedMemory `json:",omitempty"`
	// WalRoot is the fixed WAL root below which the WAL of this instance lives (phase 20, design section 17); empty is every instance of 0.2.0 (the WAL
	// is in the data directory, or an operator's link that nothing here looks at). WalCluster and WalServer are the ids the markers of the root name,
	// WalToken is the random token of the instance directory below the root, and WalDevice the mount source and file system type recorded when the root
	// was accepted (for the report). Only the manager and the move write them; WriteManaged keeps them.
	WalRoot    string `json:",omitempty"`
	WalCluster string `json:",omitempty"`
	WalServer  string `json:",omitempty"`
	WalToken   string `json:",omitempty"`
	WalDevice  string `json:",omitempty"`
	// LogDirectory is log_directory: an absolute path, or empty for "log" below
	// the data directory.
	LogDirectory string
	// Extra holds additional settings by name (for example from the cluster
	// settings); names must be plain GUC names.
	Extra map[string]string
	// Preload is the value of shared_preload_libraries; empty means PreloadLibraries. The manager sets it, for the library of kingres_columnar that the
	// installation does not contain (an instance with a library that is not there cannot start), and never saves it.
	Preload string `json:"-"`
	// Backup is the block of WAL archiving of the backup feature (design 9.1); nil while the feature is off for this instance. It is the only way that the archive
	// parameters reach the managed file: Extra still refuses them, and the Configuration page too.
	Backup *BackupBlock `json:",omitempty"`
}

// PreloadLibraries is the value of shared_preload_libraries of every instance. kingres_columnar is preloaded because it registers a WAL
// resource manager: without it a columnar table is refused every write and kingres_timepart cannot convert a partition. kingres_shard stays
// first. pg_stat_statements is preloaded because it needs shared memory that only the postmaster can set up: without it nothing is collected and its views
// fail. kingres_ldap_password (release 0.3.1) sets ldap_password_hook, so that the bind password of an LDAP rule is never in pg_hba.conf; it is loaded in every instance and does nothing until a rule names a reference. kingres_timepart and kingres_sketch need no preload. The manager leaves out a library the installation lacks (see optionalLibraries).
const PreloadLibraries = "kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password"

// preloadValue is the list the settings ask for.
func preloadValue(s ManagedSettings) string {
	if s.Preload != "" {
		return s.Preload
	}
	return PreloadLibraries
}

// RenderManaged renders kingres-managed.conf.
func RenderManaged(s ManagedSettings) (string, error) {
	if s.Port < 1024 || s.Port > 65535 {
		return "", invalid("port %d is not in 1024..65535", s.Port)
	}
	listen := s.ListenAddresses
	if listen == "" {
		listen = "localhost"
	}
	logDir := "log"
	if s.LogDirectory != "" {
		if err := validateConfPath(s.LogDirectory); err != nil {
			return "", err
		}
		logDir = s.LogDirectory
	}
	maxc := s.MaxConnections
	if maxc == 0 {
		maxc = 100
	}
	if maxc < 10 || maxc > 10000 {
		return "", invalid("max_connections %d is not in 10..10000", maxc)
	}
	settings := []kv{
		{"listen_addresses", listen},
		{"port", strconv.Itoa(s.Port)},
		{"shared_preload_libraries", preloadValue(s)},
		// A bucket move copies through logical replication on both nodes; the standbys use the
		// physical part of the same WAL. (An instance created before this setting needs a restart.)
		{"wal_level", "logical"},
		{"password_encryption", "scram-sha-256"},
		// The keytab of Kerberos (decision Q7): the administrator places it here as root. Always set, because the compiled default depends on the build and is
		// not a path that anyone would choose; the server reads the file only when a gss rule is used.
		{"krb_server_keyfile", KeytabFile},
		{"logging_collector", "on"},
		{"log_directory", logDir},
		{"log_filename", "postgresql-%a.log"},
		{"log_truncate_on_rotation", "on"},
		// The text of a statement is never written to the log (CP-03): the workbench
		// and every other session may hold secrets in literals.
		{"log_min_error_statement", "panic"},
		{"log_statement", "none"},
		{"log_min_duration_statement", "-1"},
		{"log_parameter_max_length", "0"},
		{"log_parameter_max_length_on_error", "0"},
	}
	if s.SocketDir != "" {
		if err := validateConfPath(s.SocketDir); err != nil {
			return "", err
		}
		settings = append(settings, kv{"unix_socket_directories", s.SocketDir})
	}
	if s.ClusterName != "" {
		settings = append(settings, kv{"cluster_name", s.ClusterName})
	}
	if (s.TLSCertFile == "") != (s.TLSKeyFile == "") {
		return "", invalid("TLS certificate and key must be set together")
	}
	if s.TLSCertFile != "" {
		for _, p := range []string{s.TLSCertFile, s.TLSKeyFile} {
			if err := validateConfPath(p); err != nil {
				return "", err
			}
		}
		settings = append(settings, kv{"ssl", "on"}, kv{"ssl_cert_file", s.TLSCertFile}, kv{"ssl_key_file", s.TLSKeyFile})
		settings = append(settings, kv{"ssl_min_protocol_version", "TLSv1.3"})
		if s.TLSCAFile != "" {
			if err := validateConfPath(s.TLSCAFile); err != nil {
				return "", err
			}
			settings = append(settings, kv{"ssl_ca_file", s.TLSCAFile})
		}
		if s.TLSCRLFile != "" {
			if err := validateConfPath(s.TLSCRLFile); err != nil {
				return "", err
			}
			settings = append(settings, kv{"ssl_crl_file", s.TLSCRLFile})
		}
	}
	if s.NodeConninfo != "" {
		settings = append(settings, kv{"kingres_shard.node_conninfo", s.NodeConninfo})
	}
	// The directory of the secret store, for the library that gives the bind password at login (a setting of the library: it is written only when the library is
	// in the list, so that a server without it never sees the name).
	if dir := LdapSecretDir(); dir != "" && libraryIn(preloadValue(s), HookLibrary) {
		if err := validateConfPath(dir); err != nil {
			return "", err
		}
		settings = append(settings, kv{HookLibrary + ".store_dir", dir})
	}
	// The key file that the administrator provides (secrets-key-file): the library reads the key from it and not from store.key (design 18 of credential-store-040.md).
	if kf := LdapSecretKeyFile(); kf != "" && libraryIn(preloadValue(s), HookLibrary) {
		if err := validateConfPath(kf); err != nil {
			return "", err
		}
		settings = append(settings, kv{HookLibrary + ".key_file", kf})
	}
	bl, err := backupSettings(s.Backup)
	if err != nil {
		return "", err
	}
	settings = append(settings, bl...)
	reserved := map[string]bool{}
	for _, e := range settings {
		reserved[e.k] = true
	}
	extra := map[string]string{}
	if s.MemoryMegabytes > 0 {
		dv, err := DerivedMemory(s)
		if err != nil {
			return "", invalid("%v", err)
		}
		for k, v := range dv.Settings() {
			extra[k] = v
		}
	}
	for k, v := range s.Extra {
		extra[k] = v
	}
	names := make([]string, 0, len(extra))
	for k := range extra {
		names = append(names, k)
	}
	sort.Strings(names)
	// Derived defaults come first and the override file is included after them (design
	// config-phase13.md): a later line wins, so an override beats a derived default and the
	// fixed block after the include beats an override.
	derived := map[string]string{"max_connections": strconv.Itoa(maxc), "max_prepared_transactions": strconv.Itoa(maxc), "jit": "off"}
	for _, k := range names {
		if !validGUCName(k) || reserved[k] || forbiddenExtra[k] {
			return "", invalid("setting %q cannot be set here", trunc(k))
		}
		if DerivedDefaults[k] {
			derived[k] = extra[k]
			continue
		}
		settings = append(settings, kv{k, extra[k]})
	}
	dnames := make([]string, 0, len(derived))
	for k := range derived {
		dnames = append(dnames, k)
	}
	sort.Strings(dnames)
	var sb strings.Builder
	sb.WriteString("# Generated by kingresd. Do not edit: changes are overwritten.\n")
	for _, k := range dnames {
		q, err := confValue(derived[k])
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "%s = %s\n", k, q)
	}
	sb.WriteString("include_if_exists '" + ConfigFileName + "'\n")
	for _, e := range settings {
		q, err := confValue(e.v)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&sb, "%s = %s\n", e.k, q)
	}
	return sb.String(), nil
}

// forbiddenExtra are settings that name files or run commands; the managed
// file never carries them, whatever the caller passes in Extra.
var forbiddenExtra = map[string]bool{
	"hba_file": true, "ident_file": true, "config_file": true, "data_directory": true, "external_pid_file": true,
	"include": true, "include_dir": true, "include_if_exists": true,
	"archive_command": true, "restore_command": true, "ssl_passphrase_command": true,
	"recovery_end_command": true, "archive_cleanup_command": true,
}

func validGUCName(k string) bool {
	if k == "" || len(k) > 63 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// rootedPath says whether p starts at the root: "/" on every system, and, only in a binary built for Windows (the unit
// tests of the control plane run there; the product runs on Linux), a drive letter such as "C:/".
func rootedPath(p string) bool {
	if strings.HasPrefix(p, "/") {
		return true
	}
	return runtime.GOOS == "windows" && len(p) > 3 && p[1] == ':' && p[2] == '/' && (p[0]|0x20) >= 'a' && (p[0]|0x20) <= 'z'
}

// validateConfPath checks a path that is written into postgresql.conf: it
// must be absolute, clean, free of control characters and of ".." elements.
func validateConfPath(p string) error {
	if !rootedPath(p) {
		return invalid("path %q must be absolute", trunc(p))
	}
	if strings.ContainsAny(p, "\x00\r\n") || !utf8.ValidString(p) {
		return invalid("path contains a control character")
	}
	for _, el := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if el == ".." {
			return invalid("path %q contains ..", trunc(p))
		}
	}
	if path.Clean(p) != p {
		return invalid("path %q is not clean", trunc(p))
	}
	return nil
}

// RenderIdent renders pg_ident.conf: the OS user osUser may connect as each of
// roles over the unix socket. Names that cannot be written safely are refused.
func RenderIdent(osUser string, roles []string) (string, error) {
	return RenderIdentWithNodes(osUser, roles, NodeTrust{})
}

// RenderIdentWithNodes is RenderIdent plus the map of the other servers'
// certificate names (design D3).
func RenderIdentWithNodes(osUser string, roles []string, nodes NodeTrust) (string, error) {
	if err := nodes.Validate(); err != nil {
		return "", err
	}
	if osUser == "" || len(osUser) > 64 || strings.ContainsAny(osUser, "\"\\\x00\r\n#\t ") || !utf8.ValidString(osUser) {
		return "", invalid("operating system user name %q", trunc(osUser))
	}
	var sb strings.Builder
	sb.WriteString("# Generated by kingresd. Do not edit: changes are overwritten.\n")
	sorted := append([]string(nil), roles...)
	sort.Strings(sorted)
	for _, r := range sorted {
		q, err := hbaName(r)
		if err != nil || r == "all" || r == ServiceRole {
			return "", invalid("role name %q cannot be mapped", trunc(r))
		}
		fmt.Fprintf(&sb, "%s \"%s\" %s\n", IdentMap, osUser, q)
	}
	sb.WriteString(nodes.identLines())
	return sb.String(), nil
}

var identMapRE = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// NodeConninfo builds the value of kingres_shard.node_conninfo (design D3): the
// options that make this server's outgoing node connections present its
// certificate and verify the peer's against the cluster CA and the names in it.
// The files are named, never their content; crl may be empty.
func NodeConninfo(cert, key, ca, crl string) (string, error) {
	pairs := []pgconninfo.Pair{{Key: "sslmode", Value: "verify-full"}}
	for _, kv := range [][2]string{{"sslcert", cert}, {"sslkey", key}, {"sslrootcert", ca}, {"sslcrl", crl}} {
		if kv[1] == "" {
			if kv[0] == "sslcrl" {
				continue
			}
			return "", invalid("node connection option %s needs a file", kv[0])
		}
		if err := validateConfPath(kv[1]); err != nil {
			return "", err
		}
		pairs = append(pairs, pgconninfo.Pair{Key: kv[0], Value: kv[1]})
	}
	ci, err := pgconninfo.Format(pairs...)
	if err != nil {
		return "", invalid("node connection options: %v", err)
	}
	return ci, nil
}
