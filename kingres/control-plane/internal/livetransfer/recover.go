// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package livetransfer

import (
	"context"
	"errors"
	"fmt"
	"sort"
)

// ErrNotOurs is returned by Recover when an object that the record planned exists on a server and is not this transfer's.
var ErrNotOurs = errors.New("livetransfer: an object of the plan exists and is not this transfer's")

// Recovery is what Recover found.
type Recovery struct {
	Adopted []string // planned in the record, found on the server: now created (a crash between making and marking)
	Missing []string // created in the record, gone from the server (a slot that was dropped or invalidated, an object removed by hand)
	Foreign []string // planned, found, and not ours: nothing was marked
}

// Recover compares the record with the servers after a crash, a restart or a change of leader. The order of a step is plan, make, mark, so
// the one thing a crash can leave is an object that exists while the record says planned; it is marked created (a subscription's OID is
// read and recorded again, a table is taken only when its comment is exactly this transfer's marker). A created object that is gone is
// reported and left for the keeper to raise (R18), never made again silently: a slot that was dropped has lost the position of the
// stream, and making it again would hide that. A planned object that does not exist stays planned, and the step that made it makes it.
func (r *OutRun) Recover(ctx context.Context) (Recovery, error) {
	var rec Recovery
	objs, err := r.Journal.Objects(ctx)
	if err != nil {
		return rec, err
	}
	for _, o := range objs {
		if o.State != ObjPlanned && o.State != ObjCreated {
			continue
		}
		exists, marker, err := r.exists(ctx, o)
		if err != nil {
			return rec, err
		}
		label := fmt.Sprintf("%s %s", o.Kind, o.Name)
		if o.Group >= 0 {
			label = fmt.Sprintf("group %d: %s", o.Group, label)
		}
		switch {
		case o.State == ObjCreated && !exists:
			rec.Missing = append(rec.Missing, label)
		case o.State == ObjPlanned && exists:
			if o.Side == SideTarget && isTargetObject(o.Kind) && !r.Identity.OwnsMarker(marker) {
				rec.Foreign = append(rec.Foreign, label)
				continue
			}
			if o.Side == SideTarget && o.Kind == KindSubscription {
				st, err := ReadSubscriptionOID(r.Identity, o.Group)
				if err != nil {
					return rec, err
				}
				oid, err := r.Target.QueryOID(ctx, st)
				if err != nil {
					return rec, err
				}
				if err := r.Journal.SetOID(ctx, o, oid); err != nil {
					return rec, err
				}
			}
			if err := r.Journal.Mark(ctx, o, ObjCreated); err != nil {
				return rec, err
			}
			rec.Adopted = append(rec.Adopted, label)
		}
	}
	sort.Strings(rec.Adopted)
	sort.Strings(rec.Missing)
	sort.Strings(rec.Foreign)
	if len(rec.Foreign) > 0 {
		return rec, ErrNotOurs
	}
	return rec, nil
}

func (r *OutRun) exists(ctx context.Context, o Object) (bool, string, error) {
	if o.Side == SideSource {
		ok, err := r.Source.Exists(ctx, o.Group, o.Kind, o.Name)
		return ok, "", err
	}
	return r.Target.Exists(ctx, o.Kind, o.Name)
}

// isTargetObject says whether a kind is something that the transfer makes on the target and that carries its marker: a table, or what a table needs.
func isTargetObject(kind string) bool {
	return kind == KindTable || kind == KindSequence || kind == KindType || kind == KindDomain
}
