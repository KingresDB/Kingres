// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package engine

import "context"

// Limits are the settings of the scratch restore of a verification and of a restore of a table or a database (design 7 and 12): how many relations amcheck looks at, how
// large a verification may be, whether a failed scratch directory is kept, and how many scratch instances one server runs at once. The task reads them from the settings
// when it starts and hands them to the engine in the context, so that the Engine interface stays what it was.
type Limits struct {
	// AmcheckRelations is how many of the largest relations of each database pg_amcheck looks at (verification.amcheckRelations; 0 switches the step off).
	AmcheckRelations int
	// MaxBytes limits the size of the backup a verification restores into a scratch place (verification.maxGigabytes; 0 means that the free space decides).
	MaxBytes int64
	// KeepScratchOnFailure keeps the directory of a scratch instance that failed, for the inspection (restore.keepScratchOnFailure).
	KeepScratchOnFailure bool
	// ScratchPerServer is how many scratch instances this server runs at once (restore.scratchPerServer; 0 means one).
	ScratchPerServer int
}

type limitsKey struct{}

// WithLimits returns a context that carries the limits.
func WithLimits(ctx context.Context, l Limits) context.Context {
	return context.WithValue(ctx, limitsKey{}, l)
}

// LimitsOf returns the limits of the context: the zero value (amcheck off, no size limit, nothing kept, one scratch at a time) when there are none.
func LimitsOf(ctx context.Context) Limits {
	l, _ := ctx.Value(limitsKey{}).(Limits)
	return l
}
