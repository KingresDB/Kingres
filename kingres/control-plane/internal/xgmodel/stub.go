// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

package xgmodel

import "io"

type Explore struct {
	MaxStates, Workers int
	Crash, Enumerate   bool
}

func DefaultExplore() Explore { return Explore{MaxStates: 1, Workers: 1} }
func ListAll(w io.Writer)     {}

type Report struct{ Pass bool }

func RunAll(c Explore, only string, w io.Writer, trace bool) *Report { return &Report{} }
