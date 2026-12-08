// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerpub

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

// The registration proof of the notary (design phase8-multinode-ledger.md 5.2 and 26, choice I-4).
//
// The manager leader sends the signed aggregate checkpoints to the notary and keeps the newest registration proof of each aggregate log
// (internal/ledgernotary). The proof is served as the file "notary-proof.json" below the prefix of the log and put into a bundle beside the
// checkpoint, where `kingres-verify` looks for it. It is served only with the checkpoint it belongs to: a proof is for one head (size and root),
// so a proof of an older size is never served beside a newer checkpoint. It is not signed by this cluster and is never trusted here: the verifier
// checks it against the validator set that the auditor pinned.

// NotaryProofFile is the name of the served file.
const NotaryProofFile = "notary-proof.json"

// NotaryProofSource returns the stored registration proof of a log when it is for exactly this size, false when there is none.
type NotaryProofSource func(ctx context.Context, logID, size int64) (proof []byte, ok bool, err error)

// notaryProof returns the served object for the file of an aggregate log (ErrNotFound when the log has no proof for its newest checkpoint).
func notaryProof(ctx context.Context, src NotaryProofSource, row LogRow, size int64) (Object, error) {
	if src == nil || row.Kind != KindAggregate {
		return Object{}, ErrNotFound
	}
	data, ok, err := src(ctx, row.ID, size)
	if err != nil {
		return Object{}, err
	}
	if !ok {
		return Object{}, ErrNotFound
	}
	return Object{Data: data, Mutable: true, ContentType: "application/json"}, nil
}

// checkpointSize is the size a checkpoint note says: the second line of its text (origin, size, root).
func checkpointSize(note []byte) (int64, error) {
	parts := strings.SplitN(string(note), "\n", 3)
	if len(parts) < 3 {
		return 0, errors.New("the checkpoint is not origin, size and root")
	}
	n, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || n < 0 {
		return 0, errors.New("the size of the checkpoint is not a number")
	}
	return n, nil
}
