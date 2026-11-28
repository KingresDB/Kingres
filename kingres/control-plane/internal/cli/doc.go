// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package cli is the implementation of kingres-cli, the command-line client of
// the REST API of kingresd (kingres/api/openapi.yaml).
//
// The client knows the contract only through internal/contract, the operation
// table that is generated from the contract: every request is made by operation
// id (Client.Call), so the method, the path template and the accepted query
// parameters come from the contract and never from a copy in this package.
// When the contract changes the table is regenerated and the tests of this
// package fail until every new operation is either reachable through a command
// (Command.Ops) or listed with a reason in notCovered (see coverage.go).
//
// The commands are in commands*.go. Most are data: a Spec names the operation,
// the positional arguments that fill path parameters, the flags that fill query
// parameters and body members, and the columns of the table that shows the
// answer. A few commands (login, task wait, the transfers) are code.
package cli
