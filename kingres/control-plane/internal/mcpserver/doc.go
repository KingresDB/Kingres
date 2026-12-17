// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// Package mcpserver is the Model Context Protocol server of kingres-cli
// ("kingres-cli mcp serve"). It lets an AI agent work with a KingresDB cluster
// through the REST API, with the sign-in of the person who runs it and never
// with more than that sign-in may do.
//
// The rules it keeps (docs/guide/mcp.md says the same for operators):
//
//   - The agent never holds a credential. The server speaks JSON-RPC on its
//     standard input and output only (no network listener); the bearer token of
//     the kingres-cli profile stays in this process and is sent only to the
//     server that issued it, by the client of kingres-cli.
//   - kingresd stays the authority. Every call is an ordinary REST call that
//     kingresd checks against x-required-role and audits under the signed-in
//     role. The MCP server only narrows: it hides what the role may not do and
//     what the access level of the MCP server (read, operate, admin) leaves out,
//     and it applies the allow and deny lists of the operator.
//   - A call that destroys, or with --confirm writes every call that changes
//     state, needs a confirmation: a question to the person through the client
//     (MCP elicitation) when the client can ask, otherwise a one-time token that
//     the agent must send back with the same arguments within five minutes.
//   - Secrets are not typed by the agent. A member that the contract marks
//     writeOnly (a password, a private key) is refused when it is written in
//     the arguments; the agent names a file of the secret directory instead
//     ({"$secret": "NAME"}), and the MCP server reads it.
//   - Operations that move files (uploads, downloads, CSV) and the first-run
//     setup are not offered; kingres-cli does them.
//   - Calls are rate limited, answers are cut at a size limit, and every tool
//     call can be written to a local log without its arguments.
package mcpserver

//go:generate go run ./gen -spec ../../../api/openapi.yaml -out catalog.json.gz
