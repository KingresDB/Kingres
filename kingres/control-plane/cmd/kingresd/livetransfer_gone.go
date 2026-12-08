// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package main

import (
	"context"

	"github.com/KingresDB/Kingres/kingres/control-plane/internal/livetransfer"
)

// goneTarget is the target of a run that is opened to remove what a transfer made when the other server cannot be reached or its connection is gone (review N2):
// every call fails, so the teardown makes the groups safe and leaves the objects on the target as left.
type goneTarget struct{}

func (goneTarget) Exec(context.Context, livetransfer.Stmt) error { return livetransfer.ErrTargetGone }
func (goneTarget) ExecSecret(context.Context, []livetransfer.Stmt, livetransfer.Stmt) error {
	return livetransfer.ErrTargetGone
}
func (goneTarget) QueryOID(context.Context, livetransfer.Stmt) (uint32, error) {
	return 0, livetransfer.ErrTargetGone
}
func (goneTarget) QueryText(context.Context, livetransfer.Stmt) (string, error) {
	return "", livetransfer.ErrTargetGone
}
func (goneTarget) Exists(context.Context, string, string) (bool, string, error) {
	return false, "", livetransfer.ErrTargetGone
}
func (goneTarget) TableStates(context.Context, livetransfer.Identity) ([]livetransfer.TableState, error) {
	return nil, livetransfer.ErrTargetGone
}
func (goneTarget) Count(context.Context, livetransfer.Table) (int64, error) {
	return 0, livetransfer.ErrTargetGone
}
func (goneTarget) Sequences(context.Context, []string) ([]livetransfer.SequenceState, error) {
	return nil, livetransfer.ErrTargetGone
}
func (goneTarget) TableSequences(context.Context, []string) ([]string, error) {
	return nil, livetransfer.ErrTargetGone
}
func (goneTarget) Close(context.Context) {}
