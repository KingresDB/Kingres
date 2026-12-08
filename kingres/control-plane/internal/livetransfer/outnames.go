// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The names of the objects of an outgoing transfer (design section 12, "Which publication on which group"). What stays on the cluster
// carries the record's id only. What reaches another server also carries the random part of the record (name_hex) and the identity of
// the cluster, because an id alone is a column of one cluster's system database: two clusters that push to one target both start at 1,
// and a restored system database starts again at an earlier value.

var (
	nameHexRe   = regexp.MustCompile(`^[0-9a-f]{8}$`)
	clusterIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	markerRe    = regexp.MustCompile(`^kingres-transfer:([A-Za-z0-9][A-Za-z0-9_.-]{0,62}):([1-9][0-9]{0,17}):([0-9a-f]{8})$`)
	syncSlotRe  = regexp.MustCompile(`^pg_([0-9]{1,10})_sync_[0-9]+_[0-9]+$`)
)

// ErrName is returned for an id, a group number, a random part or a cluster identity that cannot make a name.
var ErrName = errors.New("livetransfer: invalid name part")

// Identity is what makes the names of one transfer.
type Identity struct {
	ID        int64  // live_transfer.id
	NameHex   string // live_transfer.name_hex, eight lower-case hex characters
	ClusterID string // the cluster's identity, as the catalog states it
}

// Validate checks the three parts.
func (i Identity) Validate() error {
	if i.ID < 1 {
		return fmt.Errorf("%w: the id must be positive", ErrName)
	}
	if !nameHexRe.MatchString(i.NameHex) {
		return fmt.Errorf("%w: the random part must be eight hex characters", ErrName)
	}
	if !clusterIDRe.MatchString(i.ClusterID) {
		return fmt.Errorf("%w: the cluster identity has characters a name cannot carry", ErrName)
	}
	return nil
}

func idPart(id int64) (string, error) {
	if id < 1 {
		return "", fmt.Errorf("%w: the id must be positive", ErrName)
	}
	return strconv.FormatInt(id, 10), nil
}

// PublicationName is the publication on each group's primary, and the name of the role: kingres_xfer_<id>.
func PublicationName(id int64) (string, error) {
	s, err := idPart(id)
	if err != nil {
		return "", err
	}
	return "kingres_xfer_" + s, nil
}

// RoleName is the replication role of the transfer; it has the same name as the publication.
func RoleName(id int64) (string, error) { return PublicationName(id) }

// SlotName is the main slot of one group: kingres_xfer_<id>_g<group>.
func SlotName(id int64, group int) (string, error) {
	p, err := PublicationName(id)
	if err != nil {
		return "", err
	}
	if group < 0 {
		return "", fmt.Errorf("%w: the group number is negative", ErrName)
	}
	return p + "_g" + strconv.Itoa(group), nil
}

// CutName is the name of the restore point of the cut.
func CutName(id int64) (string, error) {
	p, err := PublicationName(id)
	if err != nil {
		return "", err
	}
	return p + "_cut", nil
}

// SubscriptionName is the name the subscription has on the target: kingres_xfer_<id>_<name_hex>_g<group>.
func SubscriptionName(i Identity, group int) (string, error) {
	if err := i.Validate(); err != nil {
		return "", err
	}
	if group < 0 {
		return "", fmt.Errorf("%w: the group number is negative", ErrName)
	}
	return fmt.Sprintf("kingres_xfer_%d_%s_g%d", i.ID, i.NameHex, group), nil
}

// Marker is the comment that a table made on the target carries: kingres-transfer:<cluster id>:<id>:<name_hex>.
func Marker(i Identity) (string, error) {
	if err := i.Validate(); err != nil {
		return "", err
	}
	return fmt.Sprintf("kingres-transfer:%s:%d:%s", i.ClusterID, i.ID, i.NameHex), nil
}

// ParseMarker reads a comment found on a target's table. ok is false for anything that is not a marker of this form.
func ParseMarker(comment string) (Identity, bool) {
	m := markerRe.FindStringSubmatch(comment)
	if m == nil {
		return Identity{}, false
	}
	id, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return Identity{}, false
	}
	return Identity{ID: id, NameHex: m[3], ClusterID: m[1]}, true
}

// OwnsMarker reports whether a comment is exactly the marker of this transfer. A table is treated as ours (to be dropped by an abandon
// that was asked to remove tables, or recognised by a recovery) only when it is true; a marker of another cluster or another record is
// somebody else's.
func (i Identity) OwnsMarker(comment string) bool {
	want, err := Marker(i)
	return err == nil && comment == want
}

// TablesyncSlotPrefix is the prefix of the permanent slots that the target's tablesync workers make on a group for one subscription,
// whose OID was read and recorded when the subscription was created (tablesync.c: pg_<subscription oid>_sync_<relid>_<system id>).
func TablesyncSlotPrefix(subOID uint32) string {
	return "pg_" + strconv.FormatUint(uint64(subOID), 10) + "_sync_"
}

// IsTablesyncSlot reports whether a slot name has the form of a tablesync slot of a recorded subscription OID. A slot of this form for
// an OID that no record names is never guessed to be ours (the abandon lists it and drops it only when asked by name).
func IsTablesyncSlot(slot string, recordedOIDs []uint32) bool {
	m := syncSlotRe.FindStringSubmatch(slot)
	if m == nil {
		return false
	}
	for _, o := range recordedOIDs {
		if strings.HasPrefix(slot, TablesyncSlotPrefix(o)) {
			return true
		}
	}
	return false
}

// IsUntrackedTablesyncSlot is the slot of the form that no recorded OID claims: listed with an alert, dropped on request only.
func IsUntrackedTablesyncSlot(slot string, recordedOIDs []uint32) bool {
	return syncSlotRe.MatchString(slot) && !IsTablesyncSlot(slot, recordedOIDs)
}

var mainSlotRe = regexp.MustCompile(`^kingres_xfer_[0-9]+_g([0-9]+)$`)

// GroupOfSlotName reads the group out of the name of a main slot (SlotName); ok is false for any other name.
func GroupOfSlotName(slot string) (int, bool) {
	m := mainSlotRe.FindStringSubmatch(slot)
	if m == nil {
		return 0, false
	}
	g, err := strconv.Atoi(m[1])
	return g, err == nil
}

var roleNameRe = regexp.MustCompile(`^kingres_xfer_[0-9]{1,18}(_r[0-9]{1,4})?$`)

// RoleNameGen is the replication role of one generation of the password (design section 27.12, R1): generation 1 is RoleName, generation n from 2 is
// kingres_xfer_<id>_r<n>.
func RoleNameGen(id int64, gen int) (string, error) {
	base, err := RoleName(id)
	if err != nil {
		return "", err
	}
	if gen <= 1 {
		return base, nil
	}
	if gen > 9999 {
		return "", fmt.Errorf("%w: the generation of the role is too large", ErrName)
	}
	return base + "_r" + strconv.Itoa(gen), nil
}

// ValidRoleName says whether a name is the name of a role of a transfer (any generation); nothing else is ever put into a statement as a role of a transfer.
func ValidRoleName(name string) bool { return roleNameRe.MatchString(name) }

// RoleOfTransfer says whether name is a role of the transfer with this id: the base name, or the base name and "_r" and a generation. A name that only starts
// with the base name (transfer 1 and "kingres_xfer_12") is another transfer's.
func RoleOfTransfer(id int64, name string) bool {
	base, err := RoleName(id)
	if err != nil || !ValidRoleName(name) {
		return false
	}
	if name == base {
		return true
	}
	rest, ok := strings.CutPrefix(name, base+"_r")
	if !ok || rest == "" {
		return false
	}
	_, err = strconv.Atoi(rest)
	return err == nil
}

// SubscriptionPrefix is what the names of every subscription of the transfer start with: kingres_xfer_<id>_<name_hex>_g. The random part is in it, so another
// transfer, another cluster's transfer or a subscription of an administrator is never taken for this one's.
func SubscriptionPrefix(i Identity) (string, error) {
	n, err := SubscriptionName(i, 0)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(n, "0"), nil
}

// SubscriptionGroup reads the group out of the name of a subscription of the transfer; ok is false for any other name.
func SubscriptionGroup(i Identity, name string) (int, bool) {
	p, err := SubscriptionPrefix(i)
	if err != nil {
		return 0, false
	}
	rest, found := strings.CutPrefix(name, p)
	if !found || rest == "" || (len(rest) > 1 && rest[0] == '0') {
		return 0, false
	}
	g, err := strconv.Atoi(rest)
	if err != nil || g < 0 {
		return 0, false
	}
	return g, true
}

// TableStatesSQL reads, for the subscriptions whose name starts with the prefix ($1), the schema, the table, the state letter and the name of the subscription, one row
// per table of a subscription. The caller turns the name into a group with SubscriptionGroup.
const TableStatesSQL = `SELECT n.nspname, c.relname, r.srsubstate::text, s.subname FROM pg_catalog.pg_subscription_rel r
	JOIN pg_catalog.pg_subscription s ON s.oid = r.srsubid
	JOIN pg_catalog.pg_class c ON c.oid = r.srrelid JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
	WHERE s.subdbid = (SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database()) AND left(s.subname, length($1::text)) = $1::text`

// TableStateOf makes the state of one row of TableStatesSQL; ok is false for a row that is not a subscription of the transfer or has no state.
func TableStateOf(i Identity, schema, name, state, subname string) (TableState, bool) {
	g, ok := SubscriptionGroup(i, subname)
	if !ok || state == "" {
		return TableState{}, false
	}
	return TableState{Group: g, Schema: schema, Name: name, State: state[0]}, true
}
