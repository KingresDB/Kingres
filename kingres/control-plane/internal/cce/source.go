// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package cce

import "context"

// Source is the interface that both producers (the native PostgreSQL adapter and the runner's client) implement and the applier consumes (E1).
type Source interface {
	// Hello is the description of the producer and the source, available once the connection is open.
	Hello() Hello
	// Next blocks until the next item. Items arrive in commit order; a Structure comes before the first event of its table and again when it changes.
	// The error io.EOF ends the stream; any other error ends it with a reason.
	Next(ctx context.Context) (Item, error)
	// Ack tells the producer that every transaction up to upToSeq is committed in the target with its progress row, so it may release its window and, for
	// PostgreSQL, acknowledge the slot (never ahead of the committed row, rule R9).
	Ack(ctx context.Context, upToSeq uint64) error
	// Close ends the connection.
	Close() error
}
