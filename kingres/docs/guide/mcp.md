<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The MCP server for AI agents (`kingres-cli mcp`)

`kingres-cli mcp serve` is a [Model Context Protocol](https://modelcontextprotocol.io) server. An AI agent that speaks MCP (Claude Code, Claude Desktop, or any other MCP client) can then work with a KingresDB cluster through the REST API: read the state, find and describe operations, call them and follow their tasks. It always acts **as the person who signed in with `kingres-cli`**, and never with more than that sign-in may do. The design decision is [ADR 0084](../adr/0084-ai-agents-work-through-an-mcp-server-of-kingres-cli-with-the-sign-in-of-the-person.md).

It is part of `kingres-cli` (no separate package), for Linux, macOS and Windows. It needs no change to `kingresd`: it works with any server of the same contract revision (0.57.0).

## How it is secured

| Rule | What it means |
|---|---|
| **No network listener** | The server speaks MCP (JSON-RPC 2.0) on its standard input and output only. The MCP client starts it as a child process; no port is opened. |
| **The agent never holds a credential** | The bearer token of the `kingres-cli` profile (or `--token-file`, `KINGRES_TOKEN`) stays in the `kingres-cli` process. The client of `kingres-cli` sends it only to the server that issued it, over HTTPS (plain HTTP only to the local machine), with the certificate checked. The `csrfToken` member of a session answer is removed before the agent sees it. |
| **`kingresd` stays the authority** | Every call is an ordinary REST call. `kingresd` checks its `x-required-role` against the roles of the sign-in and writes it to the audit log under the signed-in role, as for the console and the CLI. The MCP server can only narrow: it never adds a right. |
| **Narrowed by role and policy** | An operation is offered only when the roles of the sign-in allow it, the access level allows it (`--access`), and the operator's lists allow it (`--allow`, `--deny`). An operation that is not offered is refused before any request is made. |
| **Confirmation of destructive calls** | A call that destroys data or access, or changes who may do what or what the cluster trusts, needs a confirmation (see [Confirmations](#confirmations)). |
| **No secret typed by the agent** | A member that the contract marks `writeOnly` (a password, a client key, a certificate key), and members named `password`, `secretAccessKey`, `privateKey` and the like, are refused when the agent writes them in clear. The agent writes `{"$secret": "NAME"}` instead, and the MCP server reads the file `NAME` of `--secret-dir`. |
| **Checked arguments** | Path parameters must all be given and may not contain `/`, `\`, `..` or control characters; only the query parameters the contract declares are sent; a body is sent only to an operation that takes one. |
| **Limits** | At most `--calls-per-minute` REST calls a minute (default 60); an answer longer than `--max-answer-bytes` (default 256 KiB) is cut, with a note. |
| **Local log** | `--log FILE` appends one JSON line per tool call: the time, the tool, the operation, the outcome, the HTTP status, how it was confirmed and the names of the secret files used. **No argument and no answer is written.** |

Operations that are never offered: the first-run setup of a server (tag `Setup`, done with the setup token), `login` and `logout`, and the operations that move a file as a stream or take or answer something that is not JSON (uploads and downloads of exports, CSV, the upgrade package, the anchor evidence). Use `kingres-cli` for those; it checks and resumes the transfers.

## Start it

1. Sign in once with the account the agent should act as. Use the least privileged role that does the job: a `kingres_readonly` account for an agent that only looks.

   ```
   kingres-cli login --url https://db1.example.com:8091 --ca-file /etc/kingres/ca.pem --user agent_reader
   ```

2. Print the entry for your MCP client, with the policy you want:

   ```
   kingres-cli mcp config --access read
   ```

   ```json
   {
     "mcpServers": {
       "kingres": {
         "type": "stdio",
         "command": "/usr/bin/kingres-cli",
         "args": ["mcp", "serve", "--access", "read", "--confirm", "destructive"]
       }
     }
   }
   ```

   Put it in the configuration of the client (for Claude Code, the file `.mcp.json` of the project or `claude mcp add`). Global flags given to `mcp config` (`--profile`, `--url`, `--ca-file`, `--token-file`) are carried into the entry; a token never is.

3. The client starts `kingres-cli mcp serve` itself. Run `kingres-cli mcp serve` in a terminal only to test it: it reads MCP messages on the standard input and writes its own lines on the standard error.

When the sign-in expires, every tool answers that the person must run `kingres-cli login` again; start the client's server again afterwards.

## The policy flags

| Flag | Default | Meaning |
|---|---|---|
| `--access read\|operate\|admin` | `read` | `read`: only operations that read (GET). `operate`: also the changes that need at most `kingres_ops` (for example acknowledge an alert, cancel a task, start a backup run). `admin`: everything the role of the sign-in may do. The level never gives more than the role. |
| `--confirm destructive\|writes\|none` | `destructive` | Which calls need a confirmation: the destructive ones, every call that changes state, or none (the MCP client's own approval of tool calls is then the only question). |
| `--require-human` | off | Refuse a call that needs a confirmation when the client cannot ask the person (no MCP elicitation), instead of the one-time token. |
| `--allow OPS` | all | Offer only these operations: ids or patterns such as `list*,get*`; repeat the flag or separate with commas. |
| `--deny OPS` | none | Never offer these; wins over `--allow`. For example `--deny 'drop*,delete*,executeQuery'`. |
| `--secret-dir DIR` | none | The directory whose files the agent may name with `{"$secret": "NAME"}`. Names are letters, digits, `.`, `_`, `-`, no path, no leading dot; a file must be a regular file (not a link), at most 64 KiB, and on Linux and macOS mode 0600 or narrower. The content, without its line ends at the end, is the secret. On Windows, give a directory only you can open. |
| `--allow-inline-secrets` | off | Accept a secret written in the arguments of the agent. It is then in the agent's transcript and in the logs of its provider; do not switch it on without that in mind. |
| `--calls-per-minute N` | 60 | The limit of REST calls (1 to 6000). |
| `--max-answer-bytes N` | 262144 | Answers longer than this are cut (at least 4096). |
| `--log FILE` | none | The local log of the tool calls (see above); the file is made with mode 0600. |

`kingres-cli mcp operations` prints, without asking a server, which operations a policy offers and which need a confirmation (`--all` also lists the others with the reason; `--json` for a script). The role of the sign-in narrows the list further when the server runs; the tool `kingres_session` says how many operations are left.

## Confirmations

A call needs a confirmation when the scope says so. With the default scope `destructive` these are: every `DELETE`; every operation whose name starts with `abandon`, `cutover`, `delete`, `detach`, `discard`, `drain`, `drop`, `expire`, `failover`, `finish`, `kill`, `unkill`, `leave`, `rekey`, `remove`, `restart`, `retire`, `revert`, `revoke`, `rollback`, `stop` or `undistribute`; and the restores, imports, the truncate of a mirror, a re-snapshot, a change of a table's distribution, a move of the WAL directory, `executeQuery` (SQL chosen by the agent), the changes of roles, memberships, grants and network rules, the upgrade keys and the start of an upgrade, the preload list, the escrow of the CA key, atomic visibility, the cluster settings and configuration changes, the restore of the preferred primaries and the upgrade of the ledger extension. The list is `Destructive` in `internal/mcpserver/policy.go`.

How the person confirms:

- **The client can ask** (it announced MCP *elicitation*, protocol revision 2025-06-18): the MCP server sends the person, through the client, the operation, its method and path, its summary and the arguments (secrets as their `$secret` names only), and runs the call only when the person accepts. A declined or cancelled question ends the call without a request.
- **The client cannot ask**: the first call answers `confirmationRequired` with a `confirmationToken` that is valid for five minutes, once, and only for the same operation with the same arguments. The agent is told to show the person what the call does and to call again with the token only after they agree. This relies on the agent and the client to involve the person; where that is not enough, start the server with `--require-human`, and such calls are refused.

The person still sees the client's own question for each tool call, when the client asks one.

## The tools

| Tool | What it does |
|---|---|
| `kingres_session` | Who the agent acts as (the PostgreSQL role, its cluster roles, until when, which cluster), the rules of this server and how many operations are offered. |
| `kingres_search_operations` | Finds operations by words and by tag; lists only what may be called, unless `includeUnavailable` (then each with the reason). Each entry says whether it changes state and needs a confirmation. |
| `kingres_describe_operation` | One operation: method, path, required role, parameters, the JSON schema of its body with the schemas it refers to, what it answers, and whether it may be called here. |
| `kingres_get_schema` | One schema of the contract by name. |
| `kingres_call_operation` | Calls an operation with `pathParams`, `query` and `body` (and `confirmationToken` when asked for one). An answer 202 names the task. A problem answer of the server (RFC 9457) is returned as it is, as an error of the tool. |
| `kingres_wait_task` | Reads a task every two seconds until it is `done`, `failed` or `paused` (which waits for a person), up to `timeoutSeconds` (default 300, at most 1800). The task goes on after a timeout. Sends MCP progress notifications when the client gave a progress token. |
| `kingres_cluster_overview` | The summary of the cluster and the open alerts, each part only when the role may read it. |

Resources: `kingres://session`, `kingres://cluster/overview` and `kingres://operations` give the same JSON as the first, last and search tools. There are no prompts.

The descriptions, parameters and schemas come from the contract this `kingres-cli` was built from (`internal/mcpserver/catalog.json.gz`, made from `api/openapi.yaml` by `go generate ./internal/mcpserver`; a test fails when it is stale). Use a `kingres-cli` of the same release as the servers; `kingres-cli openapi --check` says whether the revisions differ.

## Examples

An agent that only reports on a production cluster:

```
kingres-cli --profile prod mcp serve --access read --deny 'executeQuery' --log ~/kingres-mcp.log
```

An agent that operates (acknowledges alerts, follows and cancels tasks, runs backups), every change confirmed by the person, and that may never drop anything:

```
kingres-cli mcp serve --access operate --confirm writes --require-human --deny 'drop*,delete*'
```

An administrator agent that may create connections to other systems, with the passwords in files:

```
mkdir -m 700 ~/.kingres-secrets && printf '%s\n' 'the password' > ~/.kingres-secrets/target-pw && chmod 600 ~/.kingres-secrets/target-pw
kingres-cli mcp serve --access admin --secret-dir ~/.kingres-secrets
```

The agent then sends `"password": {"$secret": "target-pw"}` in the body of `createTransferConnection`.

## What it does not do

- It does not keep a session of its own and does not renew the sign-in: a token lives as long as `kingresd` lets it (the setting `-session-ttl` of `kingresd`, 8 hours by default; see [settings.md](settings.md)).
- It does not offer file transfers or the first-run setup (see above).
- It does not check the semantics of a body beyond the secrets: the server validates every body against the contract and answers 400 or 422 with the fields at fault.
- It cannot tell what an agent does with what it reads. A `kingres_readonly` account can read the names of databases, roles, servers and the like; choose the account and `--allow` with that in mind.
- The token flow of confirmations depends on the agent and the client to show the person the question; `--require-human` removes it.
- It speaks MCP over standard input and output only; the HTTP transports of MCP are not built.
