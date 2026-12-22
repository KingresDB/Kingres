<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# One readiness check for a configuration change on all serving nodes (issue 117)

Status: accepted for 0.6.0 (owner decision of 2026-12-22: issues 115, 117 and 118 are in 0.6.0). Decision record:
[ADR 0088](../adr/0088-a-configuration-change-has-a-read-only-readiness-result-that-never-certifies-from-a-stale-observation.md).
Builds on [config-phase13.md](config-phase13.md) (levels, the task `config.apply`, the state of each server) and keeps
its rule that a change is applied server by server.

## The question

A deployment script changes a setting (the issue uses `kingres_shard.serializable_across_groups` from `warn` to
`refuse`) and has to know when it may route work through **any** entry node. Today a task that ends does not say
that: during `config.apply` fresh connections to different servers see the old and the new value, and the task may
end while a server that is down still has to catch up (ADR 0060 and the phase 13 rule P13R-03). The only safe check
today is to read the setting over a fresh connection on every node. The issue asks for the existing pieces (the task
steps, the per-server states and the effective values) to be combined into one **read-only** result for one change,
with an explicit ready / not ready / unknown answer, a wait with a timeout in the CLI, a statement of what the result
covers (new connections, existing sessions), and tests for a returning member, a primary switch during the rollout and
a superseding change.

## Facts checked (code and experiment)

| # | Statement | Source |
|---|---|---|
| F1 | An accepted change is recorded by the task step `record` in `kingres_cp.config_change` (one row per parameter, level and scope; `change_id`, `revision`, `task_id`, old and new value) and `kingres_cp.config_value` (the stored value with its revision). A removal deletes the `config_value` row and keeps the history row with `new_value` null | `pgconfig/apply.go` `stepRecord`, migration 0007 |
| F2 | Each server holds the revision of the configuration it last applied (`StateResponse.Revision`, read from the header of its override file by `configIdentity`), and `kingres_cp.config_server_state` holds what the last apply reported (failed with PostgreSQL's text, waiting) | `agent.go`, `store.go` |
| F3 | `POST /internal/v1/config/state` reads `pg_settings` of the **primary instance** (instance 1, the one every entry node connects to) of each server. Other instances of the server (the standbys and the primaries of other shard groups) report only their pending names and five numbers | `agent.State` |
| F4 | The effective value of a server is the stored value of the narrowest level that applies (`server`, then `serverGroup`, then `cluster`), through `Pick`; the value of a database level is `ALTER DATABASE ... SET` on instance 1 of every server | `policy.go`, `agent.applyDatabases` |
| F5 | A server that does not answer is not in `snapshot.states` (the leader lists it in `missingServers`); a server whose instance is not running is `waiting` in `serverStatus` | `leader.go` |
| F6 | **Experiment, PostgreSQL 18.7 and 19rc2** (a throwaway cluster, one session open before the reload): after a reload of the configuration file a session that has not set the parameter itself sees the new value (`work_mem`, `log_min_messages`, `statement_timeout` all changed in an open session); a session that ran `SET` keeps its own value; a session in a database that has an `ALTER DATABASE ... SET` of the parameter keeps that value. After `ALTER DATABASE ... SET work_mem` is changed, an **open** session keeps the old value and only a **new** session sees the new one | evidence in the notes of agent fr117 |
| F7 | A parameter of context `postmaster` needs a restart (`pending_restart`); a parameter of context `backend` or `superuser-backend` is read when a connection starts and never changes in an open session | PostgreSQL documentation (`pg_settings.context`); not rerun here for `backend` |

## Decisions

1. **A new read-only operation**, `getConfigReadiness`: `GET /config/readiness` with exactly one of `changeId`,
   `revision` or `taskId` (the number the client has: the `changeId` of the history, the `revision` of the change, or
   the task it got with the 202). Role `kingres_readonly`, answered by the manager leader like the other
   configuration reads. It changes nothing and starts no task.
2. **The unit is a change**: all the history rows of one revision (a request with three settings is one change with
   three rows). The result is per row and per server, and a summary.
3. **Scope** is the set of servers the change concerns (cluster level: every active server; server group level:
   the servers in the group now; server level: that server; database level: every server). `serverIds` narrows it to
   the entry nodes that will receive traffic (an unknown or unconcerned id is refused with 422). The optional
   `database` names the database whose sessions the script cares about: a stored database level value of the same
   parameter would override the change there, and is reported as `overridden`.
4. **The state of a row on a server** is one of:
   `effective` (the server runs what the stored configuration says, at a revision at least the change's),
   `waiting` (it has not got the change yet: older applied revision, instance not reloaded, the leader's catch-up has
   not reached it),
   `pendingRestart` (PostgreSQL holds the value and needs a restart; an action is needed),
   `failed` (the server's apply failed; PostgreSQL's text is shown),
   `overridden` (a narrower stored value, or the database level value for `database`, wins, so the change is not what
   this server runs; the winner is named),
   `unreachable` (the server did not answer: nothing is known about it) and
   `unknown` (the server answered but without the data the check needs, for example an older server without the
   per-instance values, or an instance that is not running).
5. **The result of the change**, the first rule that holds:
   `superseded` (a later change touched the same level, scope and parameter: this change is not what is meant any
   more; `supersededBy` names it, and the answer for the newer one is asked with that id),
   `blocked` (some server is `failed`, `overridden` or `pendingRestart`: waiting will not help, an action is needed),
   `unknown` (some server is `unreachable` or `unknown`),
   `notReady` (some server is `waiting`: it is expected to catch up),
   `ready` (every concerned server is `effective` on every row).
   Servers and rows that do not concern the scope are not listed in the decision.
6. **A stale observation never certifies a newer configuration.** The leader reads the stored revision (and the server
   of each shard group's primary) *before* it asks the servers, then reads them again *after*. If either changed, it
   asks again (twice at most); if it still changes, the answer is `unknown` with the reason "the configuration kept
   changing". Every server item carries `observedAt` (the time of its answer) and the revision it held; a row is
   `effective` only when that revision is at least the revision of the change **and** the running value is the value
   the stored configuration gives *now*; a change that was superseded is `superseded`, whatever the servers show.
7. **All instances of a server count, because of a primary switch.** The check reads the parameter on every running
   instance of the server (additive field `names` of the internal state call; the answer lists the value and the
   pending state per instance). A standby that still holds the old value makes its server `waiting` with the
   instance named: a promotion now would serve the old value. The primary of each shard group is reported (from
   the leader's replication state) so that the client sees which server serves which group. An instance that is not
   running is `unknown` (it reads the configuration when it starts, which is not observed).
8. **What the result covers** is stated in the answer, not left to the reader. `coverage.freshConnections` is always
   assessed. `coverage.existingSessions` per row (`sessionEffect`): `followReload` (a reload reaches open sessions that
   did not `SET` the parameter themselves: F6), `newConnectionsOnly` (database level values, and the contexts
   `backend` and `superuser-backend`: a client with pooled or long-lived sessions must renew them), `afterRestart`
   (context `postmaster`). `sessionRenewalRequired` is true when any row is `newConnectionsOnly`. A session that ran `SET` itself,
   a role level setting (`ALTER ROLE ... SET`, out of scope since phase 13) and a pooler that sets the value
   are **not** assessed: the answer says so in `notAssessed`.
9. **CLI**: `kingres-cli config ready (--change ID | --revision N | --task ID) [--servers a,b] [--database DB]`
   prints the result; `--wait` (the global flag) with `--wait-timeout` polls (interval 2 s, never faster than the
   leader answers) until `ready`, a result that waiting cannot fix (`blocked`, `superseded`), or the timeout, and
   prints the outstanding servers. Exit codes: 0 ready, 11 not ready or unknown when the time ran out (the existing
   timeout code), 13 (new, `ExitNotReady`) blocked or superseded. `config apply --wait` and `config revert --wait`
   do not change (they follow the task); the documentation shows the two commands one after the other.
10. **Console**: the Configuration page, History tab, gets a "Readiness" action on each change that opens a panel
    with the same table (per server state, values, observation time, outstanding action), refreshed every few
    seconds while not ready.
11. **MCP server**: the operation is read-only and is offered like the other reads (the catalog is generated from the
    contract); no change in the policy lists besides the test that every operation is classified.

### Out of scope

A readiness result for a restart (`restartPendingInstances` has its own task and states); a push or a webhook when a
change becomes ready (the CLI wait is the automation); a certificate that a client may hold a pooled connection (the
answer says what it cannot assess); a change made outside `kingresd` (a hand-edited file shows as `waiting` or
`overridden` only when the stored configuration differs).

## Interface

`getConfigReadiness` answers `ConfigReadiness`:

```
result            ready | notReady | blocked | unknown | superseded
basedOnRevision   the stored revision the answer was made against
observedAt        when the leader finished reading
changes[]         changeId, revision, taskId, name, level, scopeId, requestedValue (null: removed),
                  result (same five values), supersededBy, sessionEffect
servers[]         serverId, result, observedAt, appliedRevision, items[] (changeId, state, requestedValue,
                  effectiveValue, overriddenBy, detail), instances[] (instanceId, role, state, effectiveValue, detail)
outstanding[]     serverIds that are not effective, with the state
primaries[]       shardGroupId, serverId (where each group's primary runs)
coverage          freshConnections, existingSessions (followReload | newConnectionsOnly | afterRestart | mixed),
                  sessionRenewalRequired, notAssessed[]
```

Errors: 400 when none or more than one selector is given or a value is not a number; 404 for an unknown change,
revision or task (and for a finished task that recorded no change: the request changed nothing); 422 for a server id
outside the scope; 503 when the leader cannot read the cluster. A task that has not recorded its change yet is
`notReady` with no rows.

## Tests (named in the ADR)

Unit tests on a fake snapshot for the table of states and the five results, for the superseding change (also with
servers that hold the newer value), for a stale observation (revision moved between the two reads), for one
unreachable server returning (`unknown` then `ready`), for a primary switch (a standby instance with the old value;
the primary map changes between the two reads), for the narrower override and the database override, for the
removal of a value, and for the session effect by context. HTTP tests for the selectors and the role. CLI tests for
the exit codes and the wait loop with a fake clock. A cluster test (PostgreSQL, two servers) that applies a change
and asks the readiness. The console panel has component tests.

## What an independent reviewer should check

The ordering of the two reads (item 6), that `ready` can never come from a server that did not answer, the retry
bound, that no value of a hidden parameter is ever returned (a hidden parameter cannot be changed, so no row can
name one), the additive internal call against an older server, and the wording of what is not assessed.
