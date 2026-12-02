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

// TransferRule lets the role of one outgoing transfer connect to one database from one network of the target. It is always rendered as
// `hostssl "<database>" "<role>" <network> scram-sha-256`: a name is quoted, so the rule matches nothing but its own role and database,
// and the keyword `replication` (which would match a physical connection only) cannot be written by accident.
type TransferRule struct {
	// Database is the database that is poured out (a logical walsender matches the database name, not the keyword replication).
	Database string `json:"database"`
	// Role is kingres_xfer_<transfer id>.
	Role string `json:"role"`
	// Address is the network that the target connects from, as a CIDR.
	Address string `json:"address"`
	// Wide is the acknowledgement (wide_target_network) of a network wider than /24 (IPv4) or /64 (IPv6).
	Wide bool `json:"wide,omitempty"`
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

func (r TransferRule) line() (string, error) {
	if !transferRoleRE.MatchString(r.Role) {
		return "", invalid("role %q is not the role of a transfer", trunc(r.Role))
	}
	if r.Database == "all" || r.Database == "replication" || r.Database == "sameuser" || r.Database == "samerole" || r.Database == "samegroup" {
		return "", invalid("database %q is a keyword of pg_hba.conf, not the name of a database", trunc(r.Database))
	}
	db, err := hbaName(r.Database)
	if err != nil {
		return "", err
	}
	role, err := hbaName(r.Role)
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
	return fmt.Sprintf("hostssl   %s %s %s scram-sha-256\n", db, role, p), nil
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
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return writeAtomic(path, b)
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
		if strings.Trim(part, `"`) == name {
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
