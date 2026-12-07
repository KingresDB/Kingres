// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerpub

import (
	"context"
	"sort"

	"github.com/KingresDB/Kingres/kingres/verifier/witness"
)

// CosignatureSource returns the cosignatures of witnesses stored for the checkpoint of a log at a size (internal/ledgerwitness). A store with
// none served the checkpoint exactly as it was signed.
type CosignatureSource func(ctx context.Context, logID, size int64) ([]witness.Cosignature, error)

// WithCosignatures adds the cosignature lines of witnesses to a stored checkpoint note and returns the note to serve. The stored note is never
// changed: this is made when the file is served (the publication and the bundle). A note has room for 32 signature lines (signed-note, and the limit
// of the verifier): when the lines of the log and of the witnesses do not fit, the cosignatures with the oldest times are left out until they do.
// A cosignature of a size other than the checkpoint's cannot be here: the caller asks for the size of the note. When nothing can be added (a note
// that does not parse), the note is returned as it is.
func WithCosignatures(note []byte, cs []witness.Cosignature) []byte {
	if len(cs) == 0 {
		return note
	}
	cs = append([]witness.Cosignature(nil), cs...)
	// the newest first: those are the ones that stay when the room is short
	sort.SliceStable(cs, func(i, j int) bool {
		if cs[i].Time != cs[j].Time {
			return cs[i].Time > cs[j].Time
		}
		return cs[i].Name < cs[j].Name
	})
	for n := len(cs); n > 0; n-- {
		if _, err := witness.Attach(note, cs[:n]); err != nil {
			continue
		}
		kept := cs[:n]
		sort.Slice(kept, func(i, j int) bool { return kept[i].Name < kept[j].Name })
		out, err := witness.Attach(note, kept)
		if err != nil {
			return note
		}
		return out
	}
	return note
}
