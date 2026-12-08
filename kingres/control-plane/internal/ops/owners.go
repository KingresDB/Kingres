// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ops

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/api"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/problem"
)

// The owners of the tables of the analytics operations (review P12C-04, P12D-04; issue 57, ADR 0068).
//
// The conversion of a table and the runs of a policy drive the DDL of kingres_timepart in the session of the service role with the setting trust_table_owners on: the
// code of the owner of the table (an index expression, a check, a default) runs as that owner inside that session, and what it leaves behind would run later with the
// rights of the service role. A scheduled policy repeats this without a person in the loop. So the operations are open for a table of a superuser, for a table of a
// role on the list of trusted owners (cluster setting analytics.trustedOwners, ownertrust.go), and for the table of any other role only when the administrator turned on
// the deprecated cluster setting analytics.allowNonSuperuserOwners (default off). The rule is written once, here: ownerTrust.by.

// settingNonSuperuserOwners is the key of the (deprecated) global switch in kingres_cp.cluster_setting.
const settingNonSuperuserOwners = "analytics.allowNonSuperuserOwners"

// ownerInfo is the owner of a table; OID is the role's OID on the instance that holds the table.
type ownerInfo struct {
	Name  string
	Super bool
	OID   uint32
}

// tableOwnerOf reads the owner of a table or partition of the database the transaction is in.
func tableOwnerOf(ctx context.Context, tx pgx.Tx, schema, name string) (ownerInfo, error) {
	var o ownerInfo
	err := tx.QueryRow(ctx, `SELECT r.rolname::text, r.rolsuper, r.oid::int8 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_roles r ON r.oid = c.relowner
		WHERE n.nspname = $1 AND c.relname = $2`, schema, name).Scan(&o.Name, &o.Super, &o.OID)
	if errors.Is(err, pgx.ErrNoRows) {
		return o, notOnThisInstance(schema, name)
	}
	return o, err
}

// Who trusts an owner (the values of ownerTrustedBy).
const (
	trustSuperuser = "superuser"
	trustListed    = "listed"
	trustSwitch    = "switch"
)

// ownerTrust is the trust rule of the moment, read once per call: the switch, and the listed roles of the group of this instance by role OID.
type ownerTrust struct {
	// All is the deprecated global switch.
	All bool
	// Group is the key of the group of the instance that the check runs on.
	Group string
	// byOID maps the OID of a listed role on this instance's group to its listed name; names are all listed names, with an OID recorded for the group or not.
	byOID map[uint32]string
	names map[string]bool
}

// by says who trusts the owner: "superuser", "listed" (the role's OID is the one recorded for this group), "switch", or "" for nobody. A role that was dropped and made
// again under the same name has another OID and is not listed; a role that was renamed keeps its OID and stays trusted.
func (t ownerTrust) by(w ownerInfo) string {
	if w.Super {
		return trustSuperuser
	}
	if w.OID != 0 {
		if _, ok := t.byOID[w.OID]; ok {
			return trustListed
		}
	}
	if t.All {
		return trustSwitch
	}
	return ""
}

// changed tells whether the owner has the name of a listed role but is not that role on this group (dropped and made again, or not yet recorded for the group).
func (t ownerTrust) changed(w ownerInfo) bool {
	return t.by(w) == "" && t.names[w.Name]
}

// untrustedOwner returns the first owner that the analytics operations are not open for now.
func untrustedOwner(t ownerTrust, owners ...ownerInfo) (ownerInfo, bool) {
	for _, w := range owners {
		if t.by(w) == "" {
			return w, true
		}
	}
	return ownerInfo{}, false
}

// ownerBlockerCode is owner_not_trusted, or trusted_owner_changed for a role whose name is on the list but which is not the role that was listed.
func (t ownerTrust) ownerBlockerCode(w ownerInfo) string {
	if t.changed(w) {
		return "trusted_owner_changed"
	}
	return "owner_not_trusted"
}

// ownerNotTrustedText is the reason that the owner of a table is refused; it says what to do in the same sentence.
func (t ownerTrust) ownerNotTrustedText(w ownerInfo) string {
	if t.changed(w) {
		return fmt.Sprintf("the table is owned by role %q, whose name is on the list of trusted owners (cluster setting analytics.trustedOwners) but which is not the role that was listed "+
			"(it was dropped and made again, or its identity on this server group is not recorded): remove the name from the list and add it again if this role is to be trusted", w.Name)
	}
	return fmt.Sprintf("the table is owned by role %q, which is not a superuser and is not on the list of trusted owners (cluster setting analytics.trustedOwners); "+
		"the code of its owner would run in the session of the service role while the table is converted or maintained", w.Name)
}

// fillOwner sets TableOwner, OwnerTrusted and OwnerTrustedBy of a policy.
func (o *Ops) fillOwner(ctx context.Context, tx pgx.Tx, p *api.PartitionPolicy, schema, table string) error {
	w, err := tableOwnerOf(ctx, tx, schema, table)
	if err != nil {
		return err
	}
	t, err := o.ownerTrust(ctx)
	if err != nil {
		return err
	}
	by := t.by(w)
	trusted := by != ""
	p.TableOwner, p.OwnerTrusted = w.Name, &trusted
	if trusted {
		p.OwnerTrustedBy = &by
	}
	return nil
}

// ownerRefusal is the problem of a policy or a run for a table whose owner is not trusted.
func (t ownerTrust) ownerRefusal(w ownerInfo) error {
	return problem.New(problem.PartitionPolicyConflict, "The policy cannot run: "+t.ownerNotTrustedText(w)+".")
}

// partitionOwner is a partition whose owner is not the owner of its table.
type partitionOwner struct {
	Partition string
	Owner     ownerInfo
}

// partitionOwners lists the partitions of a table that another role owns than the table's owner (the owners that a run can touch besides the parent's, F9 of the design).
func partitionOwners(ctx context.Context, tx pgx.Tx, schema, table string) ([]partitionOwner, error) {
	// The whole tree is walked (a partition can be partitioned again): every descendant that a role other than the owner of the table owns.
	rows, err := tx.Query(ctx, `WITH RECURSIVE root AS (SELECT (quote_ident($1) || '.' || quote_ident($2))::regclass AS oid),
		tree(relid) AS (SELECT i.inhrelid FROM pg_inherits i, root WHERE i.inhparent = root.oid
			UNION SELECT i.inhrelid FROM pg_inherits i JOIN tree t ON i.inhparent = t.relid)
		SELECT n.nspname::text || '.' || c.relname::text, r.rolname::text, r.rolsuper, r.oid::int8
		FROM tree t JOIN pg_class c ON c.oid = t.relid JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_roles r ON r.oid = c.relowner
		WHERE c.relowner <> (SELECT p.relowner FROM pg_class p, root WHERE p.oid = root.oid)
		ORDER BY 1`, schema, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []partitionOwner
	for rows.Next() {
		var po partitionOwner
		if err := rows.Scan(&po.Partition, &po.Owner.Name, &po.Owner.Super, &po.Owner.OID); err != nil {
			return nil, err
		}
		out = append(out, po)
	}
	return out, rows.Err()
}

// maintainOwnerCheck reads the trust rule and the owners of a table and of its partitions afresh and returns the reason that the run is refused now, or "".
func (o *Ops) maintainOwnerCheck(ctx context.Context, db, schema, table string) (string, error) {
	t, err := o.ownerTrust(ctx)
	if err != nil {
		return "", err
	}
	var owner ownerInfo
	var parts []partitionOwner
	err = o.policyTx(ctx, db, func(tx pgx.Tx) error {
		var err error
		if owner, err = tableOwnerOf(ctx, tx, schema, table); err != nil {
			return err
		}
		parts, err = partitionOwners(ctx, tx, schema, table)
		return err
	})
	if err != nil {
		return "", wrap(err)
	}
	if w, ok := untrustedOwner(t, owner); ok {
		return t.ownerNotTrustedText(w), nil
	}
	for _, po := range parts {
		if t.by(po.Owner) == "" {
			return "partition " + po.Partition + ": " + t.ownerNotTrustedText(po.Owner), nil
		}
	}
	return "", nil
}
