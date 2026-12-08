// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/pgconninfo"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/sqlx"
)

// The statements that kingresd runs on the target of a push (design section 12, "What kingresd creates on the target"). As in outplan.go
// they are text: nothing here connects. Everything the target returns is read back with fixed formats and never copied into an error.

// Endpoint is the address of one instance of a group: the host and the port at which the target connects to its PostgreSQL.
type Endpoint struct {
	Host string
	Port int
}

// SubscriptionSpec is one subscription: the apply of one group's stream.
type SubscriptionSpec struct {
	Identity Identity
	Group    int
	// Endpoints are every instance of the group that can be its primary, so that after a failover the subscription finds the new one.
	Endpoints []Endpoint
	Database  string
	Role      string // kingres_xfer_<id>
	Password  string // the replication password; it is in the statement and nowhere else
	// RootCert is what sslrootcert says on the target: the path of the cluster's root certificate on the target's disk, or system.
	RootCert string
	// Major is the target's PostgreSQL major, from the connection test. Failover asks for a failover slot (17 and later).
	Major    int
	Failover bool
}

// SubscriptionConnInfo is the connection string of a subscription. TLS is always verify-full, because the string carries the replication
// password and a password sent where the identity of the server is not checked can be collected by whoever stands in between.
func SubscriptionConnInfo(s SubscriptionSpec) (string, error) {
	if len(s.Endpoints) == 0 {
		return "", fmt.Errorf("%w: a subscription needs at least one address", ErrPlan)
	}
	if s.Password == "" || s.RootCert == "" {
		return "", fmt.Errorf("%w: a subscription needs the password and the root certificate", ErrPlan)
	}
	hosts := make([]string, len(s.Endpoints))
	ports := make([]string, len(s.Endpoints))
	for i, e := range s.Endpoints {
		if e.Host == "" || strings.ContainsAny(e.Host, ", ") || e.Port < 1 || e.Port > 65535 {
			return "", fmt.Errorf("%w: address %d of the group cannot be written", ErrPlan, i)
		}
		hosts[i], ports[i] = e.Host, strconv.Itoa(e.Port)
	}
	return pgconninfo.Format(
		pgconninfo.Pair{Key: "host", Value: strings.Join(hosts, ",")},
		pgconninfo.Pair{Key: "port", Value: strings.Join(ports, ",")},
		pgconninfo.Pair{Key: "dbname", Value: s.Database},
		pgconninfo.Pair{Key: "user", Value: s.Role},
		pgconninfo.Pair{Key: "password", Value: s.Password},
		pgconninfo.Pair{Key: "sslmode", Value: "verify-full"},
		pgconninfo.Pair{Key: "sslrootcert", Value: s.RootCert},
		pgconninfo.Pair{Key: "target_session_attrs", Value: "primary"},
		pgconninfo.Pair{Key: "application_name", Value: "kingres-transfer"},
	)
}

// CreateSubscription is the statement that makes one group's subscription on the target. The slot exists already (the keeper made it on
// the group), so create_slot is false; the options that depend on the target's version follow the connection test: parallel streaming
// from 16, a failover slot from 17 and only when the setting asks for it.
func CreateSubscription(s SubscriptionSpec) (Stmt, error) {
	name, err := SubscriptionName(s.Identity, s.Group)
	if err != nil {
		return Stmt{}, err
	}
	pub, err := PublicationName(s.Identity.ID)
	if err != nil {
		return Stmt{}, err
	}
	slot, err := SlotName(s.Identity.ID, s.Group)
	if err != nil {
		return Stmt{}, err
	}
	if s.Major < 16 || s.Major > 19 {
		return Stmt{}, fmt.Errorf("%w: a push target is PostgreSQL 16 to 19", ErrPlan)
	}
	if s.Failover && s.Major < 17 {
		return Stmt{}, fmt.Errorf("%w: failover slots need PostgreSQL 17 or later", ErrPlan)
	}
	ci, err := SubscriptionConnInfo(s)
	if err != nil {
		return Stmt{}, err
	}
	lci, err := sqlx.QuoteLiteral(ci)
	if err != nil {
		return Stmt{}, err
	}
	lslot, err := sqlx.QuoteLiteral(slot)
	if err != nil {
		return Stmt{}, err
	}
	opts := []string{"connect = true", "enabled = true", "create_slot = false", "slot_name = " + lslot, "copy_data = true", "streaming = 'parallel'"}
	if s.Failover {
		opts = append(opts, "failover = true")
	}
	return Stmt{SQL: fmt.Sprintf("CREATE SUBSCRIPTION %s CONNECTION %s PUBLICATION %s WITH (%s)",
		sqlx.MustIdent(name), strings.TrimSpace(lci), sqlx.MustIdent(pub), strings.Join(opts, ", "))}, nil
}

// SessionHardening is what kingresd sets for its own session before a statement that carries the replication password (CREATE or ALTER SUBSCRIPTION ...
// CONNECTION), so that the target does not write the text to its log or show it in its activity views (design of the credential store, 11.5 item 2; checked on
// PostgreSQL 18 and 19, V-S3). Without them a failed CREATE SUBSCRIPTION writes the whole statement, password included, to the target's log whatever
// log_statement says, because log_min_error_statement is "error" by default. Only a superuser may set them; for any other login the function returns no
// statement, the connection test reads the target's settings instead and the start asks for the acknowledgement target_may_log_password, which only the
// target's administrator can make unnecessary. The statements run on a session of their own (Target.ExecSecret).
func SessionHardening(superuser bool) []Stmt {
	if !superuser {
		return nil
	}
	return []Stmt{
		{SQL: "SET log_statement = 'none'"},
		{SQL: "SET log_min_duration_statement = -1"},
		{SQL: "SET log_min_error_statement = 'panic'"},
		{SQL: "SET track_activities = off"},
		{SQL: "SET log_parameter_max_length_on_error = 0"},
		{SQL: "SET pg_stat_statements.track = 'none'"},
		{SQL: "SET log_transaction_sample_rate = 0"},
		{SQL: "SET log_min_duration_sample = -1"},
	}
}

// ReadSubscriptionOID reads the OID of a subscription just made, which names its tablesync slots; it is recorded in the same step.
func ReadSubscriptionOID(i Identity, group int) (Stmt, error) {
	name, err := SubscriptionName(i, group)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "SELECT oid::bigint FROM pg_subscription WHERE subname = $1 AND subdbid = (SELECT oid FROM pg_database WHERE datname = current_database())", Args: []any{name}}, nil
}

// StopSubscription is the first step of the target's side of an abandon: the workers stop, so no new tablesync slot is made.
func StopSubscription(i Identity, group int) (Stmt, error) {
	name, err := SubscriptionName(i, group)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "ALTER SUBSCRIPTION " + sqlx.MustIdent(name).String() + " DISABLE"}, nil
}

// DropSubscription detaches the subscription from its slot and drops it. It is run after the slots of the groups are gone, so the drop
// has nothing to reach back for.
func DropSubscription(i Identity, group int) ([]Stmt, error) {
	name, err := SubscriptionName(i, group)
	if err != nil {
		return nil, err
	}
	q := sqlx.MustIdent(name).String()
	return []Stmt{
		{SQL: "ALTER SUBSCRIPTION " + q + " SET (slot_name = NONE)"},
		{SQL: "DROP SUBSCRIPTION " + q},
	}, nil
}

// SetMarker is the comment that marks a table that the transfer made.
func SetMarker(i Identity, schema, table string) (Stmt, error) {
	m, err := Marker(i)
	if err != nil {
		return Stmt{}, err
	}
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return Stmt{}, err
	}
	lm, err := sqlx.QuoteLiteral(m)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "COMMENT ON TABLE " + q.String() + " IS " + lm}, nil
}

// ReadMarker reads the comment of a table. The caller decides with Identity.OwnsMarker; a table without the exact marker of this
// transfer is never dropped.
func ReadMarker(schema, table string) (Stmt, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "SELECT obj_description($1::regclass, 'pg_class')", Args: []any{q.String()}}, nil
}

// DropTable removes a table that the transfer made, when the abandon was asked to (removeTargetTables) and the marker is this
// transfer's. Without CASCADE: a dependent object of somebody else stops the drop, which is reported, and nothing else is removed.
func DropTable(schema, table string) (Stmt, error) {
	q, err := sqlx.QualifiedIdent(schema, table)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "DROP TABLE " + q.String()}, nil
}

// TargetError is every error of the adapter of the other server: a code (the SQLSTATE of a statement that failed, or one of the codes of a connection test) and nothing
// else. The text of the other server is never kept, shown or logged (rule R4, DXR-03 of phase 14).
type TargetError struct{ Code string }

// Error implements error.
func (e *TargetError) Error() string { return "the target answered with the code " + e.Code }

// AlterSubscriptionConnection moves one subscription to another role and password: ALTER SUBSCRIPTION ... CONNECTION. The statement carries the password, so it is
// run with Target.ExecSecret like CREATE SUBSCRIPTION.
func AlterSubscriptionConnection(s SubscriptionSpec) (Stmt, error) {
	name, err := SubscriptionName(s.Identity, s.Group)
	if err != nil {
		return Stmt{}, err
	}
	if !ValidRoleName(s.Role) {
		return Stmt{}, fmt.Errorf("%w: not a role of a transfer", ErrPlan)
	}
	ci, err := SubscriptionConnInfo(s)
	if err != nil {
		return Stmt{}, err
	}
	lci, err := sqlx.QuoteLiteral(ci)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: fmt.Sprintf("ALTER SUBSCRIPTION %s CONNECTION %s", sqlx.MustIdent(name), strings.TrimSpace(lci))}, nil
}

// objectKeyword is the word of a statement for a kind of object that the transfer makes on the target, besides the tables (design section 27.16).
func objectKeyword(kind string) (string, error) {
	switch kind {
	case KindTable:
		return "TABLE", nil
	case KindSequence:
		return "SEQUENCE", nil
	case KindType:
		return "TYPE", nil
	case KindDomain:
		return "DOMAIN", nil
	}
	return "", fmt.Errorf("%w: %q is not an object that the transfer makes on the target", ErrPlan, kind)
}

// SetObjectMarker is SetMarker for a table, a sequence, an enum type or a domain.
func SetObjectMarker(i Identity, kind, schema, name string) (Stmt, error) {
	kw, err := objectKeyword(kind)
	if err != nil {
		return Stmt{}, err
	}
	m, err := Marker(i)
	if err != nil {
		return Stmt{}, err
	}
	q, err := sqlx.QualifiedIdent(schema, name)
	if err != nil {
		return Stmt{}, err
	}
	lm, err := sqlx.QuoteLiteral(m)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "COMMENT ON " + kw + " " + q.String() + " IS " + lm}, nil
}

// ReadObjectMarker is ReadMarker for a table, a sequence, an enum type or a domain.
func ReadObjectMarker(kind, schema, name string) (Stmt, error) {
	if _, err := objectKeyword(kind); err != nil {
		return Stmt{}, err
	}
	q, err := sqlx.QualifiedIdent(schema, name)
	if err != nil {
		return Stmt{}, err
	}
	if kind == KindType || kind == KindDomain {
		return Stmt{SQL: "SELECT coalesce(obj_description(to_regtype($1), 'pg_type'), CASE WHEN to_regtype($1) IS NULL THEN '" + AbsentMarker + "' ELSE '' END)", Args: []any{q.String()}}, nil
	}
	return Stmt{SQL: "SELECT coalesce(obj_description(to_regclass($1), 'pg_class'), CASE WHEN to_regclass($1) IS NULL THEN '" + AbsentMarker + "' ELSE '' END)", Args: []any{q.String()}}, nil
}

// DropObject is DropTable for a table, a sequence, an enum type or a domain. Without CASCADE.
func DropObject(kind, schema, name string) (Stmt, error) {
	kw, err := objectKeyword(kind)
	if err != nil {
		return Stmt{}, err
	}
	q, err := sqlx.QualifiedIdent(schema, name)
	if err != nil {
		return Stmt{}, err
	}
	return Stmt{SQL: "DROP " + kw + " " + q.String()}, nil
}

// AbsentMarker is what ReadObjectMarker answers for an object that is not on the target (it is not a marker of any transfer).
const AbsentMarker = "kingres-absent"
