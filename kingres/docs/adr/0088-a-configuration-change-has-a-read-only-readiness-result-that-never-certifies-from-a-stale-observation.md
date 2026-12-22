<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0088: A configuration change has a read-only readiness result that never certifies from a stale observation

- Status: Accepted (owner decision of 2026-12-22 that issue 117 is built in 0.6.0; the details are the implementer's recommendation, routine choices of the design)
- Date: 2026-12-22
- Source: GitHub issue 117; design [config-readiness-issue117.md](../design/config-readiness-issue117.md); builds on [config-phase13.md](../design/config-phase13.md) and ADR 0060.

## Context

A change of a setting is applied server by server (`config.apply`). During the task fresh connections to different servers see the old and the new value, and the task may end while a server that is down still has to catch up. A deployment script that wants to route work through any entry node after a change has only the advice to read the setting on every node. The facts (code and an experiment on PostgreSQL 18.7 and 19rc2 about which sessions follow a reload) are in the design, section "Facts checked".

## Decision

1. KingresDB answers `GET /config/readiness` (operation `getConfigReadiness`, role `kingres_readonly`, no task, no change of state) for one change, selected by `changeId`, `revision` or `taskId`, optionally narrowed to some servers and a database.
2. The answer has one result, `ready`, `notReady`, `blocked`, `unknown` or `superseded`, built from a per-server and per-instance observation that the leader makes for the request. `ready` needs every concerned server to answer, to hold at least the revision of the change and to run the value that the stored configuration gives now, on every running instance. A server that did not answer makes the result `unknown`, never `ready`.
3. The leader reads the stored revision and the primary of each shard group before and after it asks the servers, and asks again (twice at most) when either moved; a later change of the same level, scope and parameter makes the result `superseded` and names it. A stale observation therefore cannot certify a newer configuration.
4. The answer says what it covers: fresh connections are assessed; open sessions are described per parameter (`followReload`, `newConnectionsOnly`, `afterRestart`) with `sessionRenewalRequired`, and sessions that set the value themselves, role level settings and poolers are named as not assessed.
5. `kingres-cli config ready` prints it; with `--wait` it polls until `ready`, a result that waiting cannot fix (exit 13, new `ExitNotReady`) or the timeout (exit 11), and lists the outstanding servers.

## Consequences

- A script can wait for a change to be effective on every node it uses with one command. The existing `config apply` and its task are unchanged.
- The internal state call gets an additive request field (`names`) and answer field (per-instance values); a server of an older build does not know them, and the result for that server is `unknown` until it is upgraded (a rolling upgrade shows `unknown`, which is true).
- A check costs one state call per server (the same as the Configuration page). It is a read on the leader; it is not a metric and does not poll in the background.
- Cost of the two-read rule: a cluster whose configuration changes continuously gets `unknown`; that is the intended answer.
- The REST contract gains one operation and its schemas (additive); the CLI, console and the MCP catalog follow.
- Not assessed, and said so: sessions that ran `SET`, role level settings, poolers. A check that a particular client's pooled connection was renewed stays the client's job.

## Alternatives considered

- **A field on the task** (`ready` in `getTask` of `config.apply`): the task ends before a down server catches up, and the question is about a state after the task, not the task. Rejected.
- **A blocking operation that returns when ready**: ties up a request and the leader for minutes, hides the intermediate answer; the polling client keeps control. Rejected; the CLI does the waiting.
- **Certify from `kingres_cp.config_server_state` alone**: that is the leader's record of the last apply, not an observation, and cannot see a server that came back with an old file or a standby that holds an old value. Rejected for `ready`; it is used only for the failed texts.
- **Only the primary instance of each server**: misses a primary switch during the rollout (the promoted standby may hold the old value). Rejected.
