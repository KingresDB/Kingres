// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package bench holds the parts of the benchmark harness of phase 17 that
// need no run: the workload definitions, the run descriptor and its
// comparability key, the statistics and the verdicts, the safety limits of a
// run on the developer machine, the run plan, and the report generator.
//
// It produces no figure by itself. A figure exists only when a person runs
// the harness on a rig; every number in the tests of this package is a
// synthetic input. See docs/design/benchmark-chaos-phase17.md.
package bench
