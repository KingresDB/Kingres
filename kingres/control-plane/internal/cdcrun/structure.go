// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cdcrun

import (
	"context"
	"encoding/hex"
	"encoding/json"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cce"
	"github.com/KingresDB/Kingres/kingres/control-plane/internal/cdcmirror"
)

// columnDescriptor is one column of the list that the record of a table keeps (design section 4, Structure).
type columnDescriptor struct {
	Name       string `json:"name"`
	Ordinal    int    `json:"ordinal"`
	SourceType string `json:"sourceType"`
	Length     int    `json:"length,omitempty"`
	Precision  int    `json:"precision,omitempty"`
	Scale      int    `json:"scale,omitempty"`
	Nullable   bool   `json:"nullable"`
	KeyOrdinal int    `json:"keyOrdinal,omitempty"`
}

// describeStructure is the digest and the descriptor list that a structure is recorded with.
func describeStructure(s *cce.Structure) (digest string, columns json.RawMessage) {
	list := make([]columnDescriptor, 0, len(s.Columns))
	for _, c := range s.Columns {
		list = append(list, columnDescriptor{c.Name, c.Ordinal, c.SourceType, c.Length, c.Precision, c.Scale, c.Nullable, c.KeyOrdinal})
	}
	d := s.Digest()
	b, _ := json.Marshal(list)
	return hex.EncodeToString(d[:]), b
}

// checkStructure is rule C8 at the boundary of a transaction: the structure that the stream announces for a table is compared with the one recorded for it. A difference blocks
// the table with structure_changed at this place, writes the journal line, and either pauses the mirror (onBlockedTable = pause, the default) or lets the other tables go on
// (skip, and a mirror in a cutover, which the readiness check then finds blocked); nothing of the table is applied from here on. skip says that the plan has no table for it.
func (r *Runner) checkStructure(ctx context.Context, st *state, name string, s *cce.Structure) (skip bool, err error) {
	if s.FromCatalog { // read from the catalog of the source by a runner whose connector had not named the table yet (a truncate first): its type texts and lengths are not the connector's, so it is neither recorded nor compared; the next row event brings the connector's descriptor
		return false, nil
	}
	digest, cols := describeStructure(s)
	sc, tb := split(name)
	changed, old, err := r.Store.RecordStructure(ctx, r.MirrorID, sc, tb, digest, cols)
	if err != nil || !changed {
		return false, err
	}
	return r.structureChanged(ctx, st, name, old, digest)
}

// structureChanged is what a changed structure does: it blocks the table with structure_changed, journals it, and pauses the mirror, or lets the others go on (skip, a cutover).
func (r *Runner) structureChanged(ctx context.Context, st *state, name, old, digest string) (skip bool, err error) {
	sc, tb := split(name)
	if err := r.Store.BlockTable(ctx, r.MirrorID, sc, tb, "structure_changed", []byte(`{}`)); err != nil {
		return false, err
	}
	st.set(name, "blocked", "structure_changed")
	_ = r.Store.AppendEvent(ctx, r.MirrorID, "structure_changed", name, map[string]string{"recorded": old, "announced": digest})
	st.mu.Lock()
	cur := st.m.State
	st.mu.Unlock()
	if cdcmirror.OnBlocked(st.settings().OnBlocked) == cdcmirror.BlockedSkip || cur == "cutover" {
		return true, nil
	}
	return false, &PauseError{Table: name, Code: "structure_changed"}
}
