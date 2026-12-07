// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package ledgerpub

import (
	"encoding/base64"
	"strings"
)

// The closing statement of an aggregate log that an epoch change closed (design phase8-multinode-ledger.md 5.1, review finding N5).
//
// The signed statement that was sent to the witnesses is kept in the detail of the row of the closed log:
//
//	retired: aggregate-epoch closes <old origin> <size> <base64 root> <base64 of the signed note>
//
// and is served as the file "epoch-closing" below the prefix of that log, and put into a bundle beside its checkpoint, so that an
// auditor can check the signature of the cluster on it and compare its size and root with the `closes` line of the successor.

// ClosedAggregatePrefix starts the detail of an aggregate log that an epoch start closed.
const ClosedAggregatePrefix = "retired: aggregate-epoch closes "

// EpochClosingFile is the name of the served file.
const EpochClosingFile = "epoch-closing"

// ClosingNote returns the signed closing statement kept in the detail of a closed aggregate log, false when there is none (a log that
// was closed by an older version, which kept only the head).
func ClosingNote(detail string) ([]byte, bool) {
	rest, ok := strings.CutPrefix(detail, ClosedAggregatePrefix)
	if !ok {
		return nil, false
	}
	f := strings.Fields(rest)
	if len(f) < 4 {
		return nil, false
	}
	b, err := base64.StdEncoding.Strict().DecodeString(f[3])
	if err != nil || len(b) == 0 {
		return nil, false
	}
	return b, true
}
