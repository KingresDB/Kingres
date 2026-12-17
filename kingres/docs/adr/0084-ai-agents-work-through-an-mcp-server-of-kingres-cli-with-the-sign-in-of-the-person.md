<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0084: AI agents work through an MCP server of kingres-cli, with the sign-in of the person

- Status: Accepted (the owner accepted the feature for release 0.5.2 on 2026-12-17)
- Date: 2026-12-16
- Source in architecture.md: none (the control plane, phase 3, and the REST contract are the base; no section covers AI agents)

## Context

Operators want AI agents (MCP clients such as Claude Code) to work with a KingresDB cluster: look at its state, find what is wrong, and make changes the person asks for. The REST API (`kingres/api/openapi.yaml`, 398 operations in revision 0.58.0) already covers everything the console and `kingres-cli` do, and `kingresd` already checks every call against `x-required-role` and audits it under the signed-in role (`internal/auth`, `internal/httpapi`).

An agent must not get more than the person who runs it, must not hold the person's credentials (what an agent reads ends up in its transcript and in the logs of its provider), and must not destroy data on a misunderstanding. Agents also type whatever their context suggests, including passwords.

`kingres-cli` already holds a bearer token per profile, sends it only to the server that issued it, refuses plain HTTP to another machine, checks every call against the contract table (`internal/contract`), and links no YAML parser and no PostgreSQL driver (DEPENDENCIES.md).

## Decision

KingresDB provides an MCP server as `kingres-cli mcp serve`:

- It speaks MCP over standard input and output only, started by the MCP client; it opens no port.
- It calls the REST API with the client and the sign-in of `kingres-cli`. The agent never sees the token. `kingresd` remains the only authority over what a role may do; the MCP server only narrows what is offered: by the roles of the sign-in, by an access level (`read`, the default; `operate`; `admin`) and by the operator's allow and deny lists.
- It offers seven generic tools (session, search, describe, schema, call, wait for a task, overview) over every operation of the contract, not one tool per operation, so that an agent finds what it needs without 398 tool definitions in its context.
- Calls that change the cluster need a confirmation of the person, by MCP elicitation. The rule is an explicit list of the ids of the operations that need none (those that plan, preview or check inside the cluster, or add a copy, a proof or a warm-up run; `startBackupRun`, `startLedgerVerification` and `createLedgerBundle` are not on it, because they reach a backup repository or an anchor target), not a rule about names and not a list of the dangerous ones: an operation that is not on the list, including every operation a later contract adds, is confirmed until it is judged safe. Pausing a run, acknowledging an alert, anything that makes the cluster connect outward or shows its data or address to a third party, and `executeQuery` (any SQL the role may run) are never on it; `executeQuery` is confirmed under every scope and is offered only with `--access admin`. The question shows bounded arguments (a longer call is cut with a loud line, or refused), and a declined question starts a cool-down. A client that cannot ask is refused such calls (`--require-human`, the default); `--require-human=false` accepts a one-time token bound to the operation and its arguments instead.
- A `{"$secret": NAME}` reference is taken only in the place of a member that the schema of the operation declares and that holds a secret (never under a key the agent chose in a free-form object; the one exception is a declared free-form member named `credentials` or `secrets`, such as the credentials of an anchor target, where every member is a secret and a reference is taken), and a secret the server repeats is hidden from the agent, also in its JSON-escaped forms. Answers of the cluster are framed as data.
- A secret member (`writeOnly` in the contract, or a known secret name) written in clear is refused; the agent names a file of an operator-chosen directory instead.
- The descriptions and schemas come from a catalog generated from the contract at build time and embedded (`go generate ./internal/mcpserver`), checked by a test, so the binary still links no YAML parser and needs no new module.

## Consequences

- Every operation of the API is reachable by an agent, with no change to `kingresd`, its contract or its audit; the audit log shows the calls under the signed-in role and the `User-Agent` of `kingres-cli`.
- The risk of an agent is bounded by the account it signs in with; the guide asks for the least privileged account. The default access level is `read`.
- The token path of confirmations depends on the agent and its client to show the question to the person, since the agent reads the token itself. It is off by default and documented as such.
- `kingres-cli` grows by the embedded catalog (about 270 KB compressed) and the package `internal/mcpserver`; the catalog is regenerated with the contract.
- File transfers and the first-run setup are not offered; agents point the person to `kingres-cli` for them.
- The answers are cut at a size limit and the calls are rate limited per process; neither replaces the limits of `kingresd`.

## Revisions before acceptance

Revised in the review of 0.5 (branch kingres-19-0.5-mcp), before this record was accepted: the first version confirmed a named list of dangerous operations and took the token path by default. A review showed that the list missed operations such as `setBackupRetention`, `createBackupRepository` and `setLdapBindSecret`, that the agent could confirm alone through the token, and that a secret reference in any member let the agent read the secret back.

Revised again in the review of pull request 94 (2026-12-17): the rule of the safe operations was a list of name prefixes (`check`, `test`, `pause`, ...), which confirmed no later operation of such a name and let through pauses, the silencing of an alert and calls that make the cluster connect outward; it is now an explicit list of ids. `executeQuery` is confirmed under every scope and offered only with `--access admin`. A `$secret` reference is taken only for members the schema declares. The question shows bounded arguments and a declined question starts a cool-down. The checks of the secret files include the owner, the directory and hard links, and the framing of answers is made after the cut.

No **[Needs verification]** item of architecture.md is involved.

## Alternatives considered

- **An MCP endpoint served by `kingresd` over HTTP.** It would need a new authentication path for agents (tokens an agent holds), a new network surface on every server, and changes to the contract; the agent would hold the credential. Not chosen.
- **One MCP tool per REST operation.** 398 tools exceed what clients show and what fits an agent's context, and every contract change would change the tool list. The generic tools with search and describe give the same reach.
- **A separate `kingres-mcp` binary.** It would duplicate the profile, TLS and token handling of `kingres-cli` and need its own package; a subcommand reuses them.
- **No confirmation, relying on the client's approval of tool calls.** Some clients approve tool calls once for a whole session; a dropped database cannot be undone. `--confirm none` and `--require-human=false` keep that option for an operator who wants it, and the guide says plainly that nothing then asks the person.
