// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// TransferFile is the name of the file in an instance directory that records the access rules of the outgoing live transfers (phase 24).
// Like the trust of the other servers it is public information: the rules name a role, a database and a network, never a password.
const TransferFile = "kingres-transfer.json"

// MaxTransferRules bounds the rules of all transfers of the cluster that one instance carries.
const MaxTransferRules = 256

// Narrowest networks that a transfer rule may name without the acknowledgement of a wide target network.
const (
	minTransferPrefix4 = 24
	minTransferPrefix6 = 64
)

var transferRoleRE = regexp.MustCompile(`^kingres_xfer_[0-9]{1,18}$`)

// The kinds of a transfer rule. The empty kind admits the role from one network of the target; the two reject kinds close every other way in for the
// role (they come after the admitting rules of the same role and before the rules of the administrator; the first match wins).
const (
	// TransferAllow admits the role to one database from one network, over TLS, with a password.
	TransferAllow = ""
	// TransferRejectOther refuses the role every connection (every database, and a physical replication connection) that no admitting rule above took: it is
	// written when the transfer names the addresses of its target (targetAddresses).
	TransferRejectOther = "reject_other"
	// TransferRejectNoTLS refuses the role every connection without TLS and every physical replication connection: it is written when the transfer names no
	// address, so that the role is at least never admitted over a connection that is not encrypted.
	TransferRejectNoTLS = "reject_nossl"
)

// TransferRule lets the role of one outgoing transfer connect to one database from one network of the target. It is rendered as
// `hostssl "<database>" <role> <network> scram-sha-256`. The database is quoted, so the rule matches nothing but its own database, and the keyword
// `replication` (which would match a physical connection only) cannot be written by accident. The role field is a regular expression (PostgreSQL 16 and
// later) that names the role of the transfer and the roles of its later generations (kingres_xfer_<id>_r<n>, made by the rotation of the password) and no
// other role, so a rotation never turns the target away.
type TransferRule struct {
	// Kind is TransferAllow (empty), TransferRejectOther or TransferRejectNoTLS. A reject rule has no database and no address.
	Kind string `json:"kind,omitempty"`
	// Database is the database that is poured out (a logical walsender matches the database name, not the keyword replication).
	Database string `json:"database"`
	// Role is kingres_xfer_<transfer id>.
	Role string `json:"role"`
	// Address is the network that the target connects from, as a CIDR.
	Address string `json:"address"`
	// Wide is the acknowledgement (wide_target_network) of a network wider than /24 (IPv4) or /64 (IPv6).
	Wide bool `json:"wide,omitempty"`
	// Reject makes the rule the other kind: the role of the person who asked for an INCOMING transfer is refused every login to the private database of that
	// transfer, over TLS and without (hostssl and hostnossl, address all), so the database that the cluster writes into is reached by the router's node sessions
	// and by nobody else. Role is then any role name (not a keyword, not the service role); Address and Wide are not used.
	Reject bool `json:"reject,omitempty"`
	// Closed makes a Reject rule shut the private database: every role is refused, on the local socket and over TCP, from before the rule that admits the roles of
	// kingresd's own sessions. The rules of the servers of the cluster and of the service role stand before it, so node sessions and kingresd are admitted. It is set
	// once the structure of the private database is made, and it needs no removal before the finish: the database then has another name.
	Closed bool `json:"closed,omitempty"`
}

// TransferRules are the rules of every outgoing transfer, with the revision of the set as a whole (one counter per cluster).
type TransferRules struct {
	Revision int64          `json:"revision"`
	Rules    []TransferRule `json:"rules"`
}

// Validate checks every rule. The role and the database pass the same validator as the rules of the administrator, because a bad name
// stored here would break every later write of pg_hba.conf.
func (t TransferRules) Validate() error {
	if t.Revision < 0 {
		return invalid("the revision of the transfer rules is negative")
	}
	if len(t.Rules) > MaxTransferRules {
		return invalid("too many transfer rules")
	}
	for i, r := range t.Rules {
		if _, err := r.line(); err != nil {
			return fmt.Errorf("transfer rule %d: %w", i+1, err)
		}
	}
	return nil
}

// roleField is the user field of the rules of a role: a regular expression that matches the role and its generations and nothing else. It holds no comma, which
// would split the list of a pg_hba.conf field.
func roleField(role string) string {
	return "/^" + role + "(_r[0-9]+)?$"
}

func (r TransferRule) line() (string, error) {
	if r.Reject {
		return r.rejectLines()
	}
	if !transferRoleRE.MatchString(r.Role) {
		return "", invalid("role %q is not the role of a transfer", trunc(r.Role))
	}
	field := roleField(r.Role)
	switch r.Kind {
	case TransferRejectOther:
		return fmt.Sprintf("host      all %s all reject\nhost      replication %s all reject\n", field, field), nil
	case TransferRejectNoTLS:
		return fmt.Sprintf("hostnossl all %s all reject\nhost      replication %s all reject\n", field, field), nil
	case TransferAllow:
	default:
		return "", invalid("kind %q of a transfer rule is not known", trunc(r.Kind))
	}
	if r.Database == "all" || r.Database == "replication" || r.Database == "sameuser" || r.Database == "samerole" || r.Database == "samegroup" {
		return "", invalid("database %q is a keyword of pg_hba.conf, not the name of a database", trunc(r.Database))
	}
	db, err := hbaName(r.Database)
	if err != nil {
		return "", err
	}
	if r.Address == "all" {
		return "", invalid("a transfer rule names a network, not all")
	}
	p, err := netip.ParsePrefix(r.Address)
	if err != nil {
		return "", invalid("address %q is not a CIDR network", trunc(r.Address))
	}
	p = p.Masked()
	floor := minTransferPrefix6
	if p.Addr().Unmap().Is4() {
		floor = minTransferPrefix4
		p = netip.PrefixFrom(p.Addr().Unmap(), max(p.Bits()-(p.Addr().BitLen()-32), 0))
	}
	if p.Bits() < floor && !r.Wide {
		return "", invalid("network %s is wider than /%d: it needs the acknowledgement wide_target_network", p, floor)
	}
	return fmt.Sprintf("hostssl   %s %s %s scram-sha-256\n", db, field, p), nil
}

// closedLines renders the rules that shut private databases; pg_hba.conf carries them before the rule of the sessions of the roles (RenderHBAForBuildPolicy).
func (t TransferRules) closedLines() string {
	var sb strings.Builder
	for _, r := range t.Rules {
		if !r.Reject || !r.Closed {
			continue
		}
		db, err := hbaName(r.Database)
		if err != nil {
			continue
		}
		fmt.Fprintf(&sb, "local     %s all reject\nhost      %s all all reject\n", db, db)
	}
	return sb.String()
}

// hbaLines renders the transfer rules, in the order given.
func (t TransferRules) hbaLines() string {
	var sb strings.Builder
	for _, r := range t.Rules {
		if l, err := r.line(); err == nil {
			sb.WriteString(l)
		}
	}
	return sb.String()
}

// Transfer returns the recorded transfer rules of instance id (none when none).
func (m *Manager) Transfer(id int) (TransferRules, error) {
	dir, err := m.Dir(id)
	if err != nil {
		return TransferRules{}, err
	}
	b, err := os.ReadFile(filepath.Join(dir, TransferFile)) //nolint:gosec // fixed name below the manager root
	if errors.Is(err, os.ErrNotExist) {
		return TransferRules{}, nil
	}
	if err != nil {
		return TransferRules{}, err
	}
	var t TransferRules
	if err := json.Unmarshal(b, &t); err != nil {
		return TransferRules{}, fmt.Errorf("instance: %s: %w", TransferFile, err)
	}
	return t, t.Validate()
}

// SetTransfer records the transfer rules of instance id; pg_hba.conf is rewritten by WriteHBA, which the caller then calls and reloads (as
// for SetTrust). An empty set removes the file, so a cluster that never used the feature has no trace of it (rule R1).
func (m *Manager) SetTransfer(id int, t TransferRules) error {
	if _, err := m.Managed(id); err != nil {
		return err
	}
	if err := t.Validate(); err != nil {
		return err
	}
	dir, _ := m.Dir(id)
	path := filepath.Join(dir, TransferFile)
	if len(t.Rules) == 0 {
		transferMu.Lock()
		defer transferMu.Unlock()
		m.noteTransfer(id, nil)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	transferMu.Lock()
	defer transferMu.Unlock()
	if err := writeDurable(path, b); err != nil {
		return err
	}
	m.noteTransfer(id, nil)
	return nil
}

// RuleMatch is the rule of a pg_hba.conf that a connection meets first.
type RuleMatch struct {
	// Line is the number of the line of the text (from 1) and Text the line itself.
	Line   int
	Text   string
	Method string
}

// FirstMatch reads the rules of a pg_hba.conf that RenderHBA wrote and returns the first rule that a connection of the given type
// (hostssl for TLS, host without), to the database, as the role, from the address, meets. It reads only what this package writes: quoted
// names or the word all, a CIDR or all, one method. found is false when no rule matches, which PostgreSQL treats as a refusal.
func FirstMatch(text, connType, database, role string, addr netip.Addr) (RuleMatch, bool) {
	addr = addr.Unmap()
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		typ, dbs, users, address, method := f[0], f[1], f[2], f[3], f[4]
		switch typ {
		case "local":
			continue
		case "hostssl":
			if connType != "hostssl" {
				continue
			}
		case "hostnossl":
			if connType != "host" {
				continue
			}
		}
		if !listHas(dbs, database) || !listHas(users, role) {
			continue
		}
		if address != "all" {
			p, err := netip.ParsePrefix(address)
			if err != nil || !p.Contains(addr) {
				continue
			}
		}
		return RuleMatch{Line: i + 1, Text: line, Method: method}, true
	}
	return RuleMatch{}, false
}

// listHas reports whether a comma list of quoted names, or the word all, names the name.
func listHas(list, name string) bool {
	if list == "all" {
		return true
	}
	for _, part := range strings.Split(list, ",") {
		// A transfer rule names its role by a regular expression (a field that starts with a slash, as in pg_hba.conf); it holds no comma.
		if strings.HasPrefix(part, "/") {
			if re, err := regexp.Compile(part[1:]); err == nil && re.MatchString(name) {
				return true
			}
			continue
		}
		if strings.Trim(strings.TrimPrefix(part, "+"), `"`) == name { // a member of a "+" role is not known to this model: the role itself matches
			return true
		}
	}
	return false
}

// AcceptsTransferRole says whether, under the rules that RenderHBA wrote, the role of a transfer logs in to its database from the address
// of the target with a password over TLS, and which rule decides. A transfer is never started into a rule set that would turn the target
// away: a node rule of a peer's network that comes first and asks for a certificate, a reject, or no rule at all.
func AcceptsTransferRole(text, database, role string, addr netip.Addr) (RuleMatch, bool) {
	m, found := FirstMatch(text, "hostssl", database, role, addr)
	return m, found && m.Method == "scram-sha-256"
}

// transferMu serialises the writes of the record of the transfer rules of every instance of this process.
var transferMu sync.Mutex

// writeDurable writes a file so that a crash leaves the old one or the new one and never a half: a temporary file with a name of its own
// in the same directory, written, flushed to disk, renamed over the old one, and the directory flushed too.
func writeDurable(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".kingres-transfer-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error { _ = f.Close(); _ = os.Remove(tmp); return err }
	if err := f.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := f.Write(b); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if d, err := os.Open(dir); err == nil { // a directory cannot always be flushed (Windows); the file is
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

var damagedTransfer sync.Map // instance id -> error

// noteTransfer records, or clears, that the transfer rules of an instance could not be read, and logs it once per change.
func (m *Manager) noteTransfer(id int, err error) {
	if err == nil {
		damagedTransfer.Delete(m.root + "/" + fmt.Sprint(id))
		return
	}
	if _, was := damagedTransfer.Swap(m.root+"/"+fmt.Sprint(id), err); !was && m.log != nil {
		m.log.Error("the record of the transfer rules cannot be read: the rules of the transfers are left out of pg_hba.conf until it is written again", "instance", id, "error", err)
	}
}

// TransferDamaged returns the error that made the transfer rules of an instance be left out of pg_hba.conf, or nil.
func (m *Manager) TransferDamaged(id int) error {
	if v, ok := damagedTransfer.Load(m.root + "/" + fmt.Sprint(id)); ok {
		return v.(error)
	}
	return nil
}

// syncTransferRecord makes the record of the transfer rules of instance to the record of instance from (a standby follows the instance it copies its rules from).
// It reports whether the file of to changed. A source without a record removes the record of to.
func (m *Manager) syncTransferRecord(from, to int) (bool, error) {
	fdir, err := m.Dir(from)
	if err != nil {
		return false, err
	}
	tdir, err := m.Dir(to)
	if err != nil {
		return false, err
	}
	transferMu.Lock()
	defer transferMu.Unlock()
	want, rerr := os.ReadFile(filepath.Join(fdir, TransferFile)) //nolint:gosec // fixed name below the manager root
	have, herr := os.ReadFile(filepath.Join(tdir, TransferFile)) //nolint:gosec // fixed name below the manager root
	switch {
	case errors.Is(rerr, os.ErrNotExist):
		if errors.Is(herr, os.ErrNotExist) {
			return false, nil
		}
		if err := os.Remove(filepath.Join(tdir, TransferFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		return true, nil
	case rerr != nil:
		return false, rerr
	case herr == nil && string(have) == string(want):
		return false, nil
	}
	return true, writeDurable(filepath.Join(tdir, TransferFile), want)
}

// rejectLines is the pair of lines of a reject rule. Both connection types are written (a connection is hostssl or it is not), so no login of the role reaches the
// database whatever the client asks for; the lines come before the rules of the administrator, so a wide accept of the administrator cannot let the role in.
func (r TransferRule) rejectLines() (string, error) {
	if r.Address != "" || r.Wide {
		return "", invalid("a reject rule names no address")
	}
	for _, kw := range []string{"all", "replication", "sameuser", "samerole", "samegroup"} {
		if r.Database == kw {
			return "", invalid("database %q is a keyword of pg_hba.conf, not the name of a database", trunc(r.Database))
		}
	}
	if r.Role == "all" || r.Role == ServiceRole || r.Role == "" {
		return "", invalid("a reject rule names the role of a person, not %q", trunc(r.Role))
	}
	db, err := hbaName(r.Database)
	if err != nil {
		return "", err
	}
	role, err := hbaName(r.Role)
	if err != nil {
		return "", err
	}
	// "+" names the role and every role that is a member of it: a member inherits CONNECT on the database and could create what the applier's SET ROLE then runs (review M3)
	return fmt.Sprintf("hostssl   %s +%s all reject\nhostnossl %s +%s all reject\n", db, role, db, role), nil
}

// RejectTransferRule is the rule that refuses the role of the requester of an incoming transfer the private database of the transfer.
func RejectTransferRule(database, role string) TransferRule {
	return TransferRule{Database: database, Role: role, Reject: true}
}
