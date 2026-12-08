<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The open alert counts of the cluster overview (issue 66)

Status: design and fix, 2026-12-08, release 0.4.0. REST contract 0.53.0 (a placeholder number of this branch; the other branches hold 0.49.0 to 0.52.0).

## 1. The problem

`GET /api/v1/cluster` never filled `ClusterOverview.openAlerts`, so `{critical, warning, info}` was always `{0,0,0}`, and `GET /api/v1/cluster/summary` answered a fixed `"openAlerts": 0`. The open-alert banner of the console, the count on the Dashboard and `kingres-cli cluster status` therefore never showed anything. This has been so since 0.1.0. Alerts are kept per server: each server has the table `kingres_cp.alert` of its own system database, plus the local file store of ADR 0065 while that database is a standby. `GET /alerts` already gathers them from every server (`listAlerts`, `monitor.ListAfter` locally and `askAll` to the peers) and answers `partial` and `missingServers`.

## 2. Decisions (owner, 2026-12-08)

1. `openAlerts` counts the alerts in state `open` (not acknowledged, not resolved), per severity, across all servers, with exactly the set that `GET /alerts?state=open` lists. That includes the local store of ADR 0065 and its hiding rule (the open alerts of the table that the local store replaces are left out). The monitor code is reused; there is no second query.
2. The other servers are asked through the existing gather mechanism, under the same bound as `listAlerts`. A server that does not answer never makes `GET /cluster` fail or wait longer than the gather bound. A server on 0.3.x does not know the new gathered call: its count is missing, not zero.
3. The contract change is additive: `openAlerts.partial` and `openAlerts.missingServers` (the item type of `AlertPage.missingServers`), contract 0.53.0.
4. `GET /cluster/summary` `openAlerts` is the sum of the same counts.
5. The console shows the real counts, says that they may be incomplete when `partial`, and names the missing servers.
6. `kingres-cli cluster status` shows critical, warning and info and a partial marker, in the table and in `--json`.

## 3. How the counts travel (the cheapest correct way)

**Locally.** `monitor.CountOpen` calls `ListAfter` with state `open`, no severity and no cursor, with a generous bound, and tallies the result by severity (`monitor.TallyOpen`). Because it is `ListAfter`, the table query, the hiding rule of the local store and the local store itself are the same code that `GET /alerts?state=open` runs, so the count and the list cannot disagree. Open alerts are one per kind and subject, so the read is small; it is bounded (100000) only against a damaged table.

**From the other servers.** Three ways were considered.

- Page `listAlerts?state=open` from every peer and count: correct and needs no new call, but it moves whole alerts (titles and messages) to count them, takes several round trips for a busy cluster, and every `GET /cluster` poll of the console would pay for it.
- A new gathered call with its own operation: needs a new operation in the contract, a new path or a hidden operation, and a role rule of its own.
- **Chosen: the gathered form of the existing operation `getClusterSummary`.** A gathered request names `getClusterSummary`; the answering server runs it through the same pipeline (the role is derived again from its own catalog, `kingres_stats` is enough) and, because the request is gathered, answers only `{"openAlerts": {critical, warning, info}}` (its own counts, a few numbers). No new operation, path or role. One round trip per server, in parallel, each with its own deadline (`GatherTimeout`, 3 s by default), through `askAll` and `gather.Fanout` as for the lists.

The same call serves `GET /cluster` (the caller has `kingres_readonly`, which includes `kingres_stats`) and `GET /cluster/summary` (a `kingres_stats` account), so the summary's account is never refused by a peer for lack of the role that `listAlerts` needs.

**Mixed versions.** A 0.3.x server's `getClusterSummary` is not in its list of gatherable operations, so the gathered request is refused (`refused`); an answer without a usable `openAlerts` object (for example the plain summary, where `openAlerts` is an integer) is `invalidAnswer`; both are named in `missingServers`. The number is never 0 by default: until the whole cluster runs 0.4.0 the answer is partial. A negative number, or a number that would overflow the sum, is also `invalidAnswer`.

**Who sees what.** A `kingres_stats` account sees the total count of open alerts (`GET /cluster/summary`) but not the alerts themselves (`listAlerts` needs `kingres_readonly`).

**A count that hit its bound.** The local count reads at most 100000 open alerts (a guard against a damaged table). If the read reaches that bound the count may be truncated, so this server is named in `missingServers` with the existing reason `invalidAnswer` and `partial` is true; no new reason value, so the contract does not change. The local count runs at the same time as the peers are asked, so the worst case is one bound.

**Failure of this server's own count.** If the system database of this server cannot be read, the overview still answers: the server names itself as missing (`unreachable`) and the numbers are the sum of the others. `GET /cluster` never fails because of the alert counts. A server without a managed instance (no alert store) counts zero and is complete.

## 4. The contract (0.53.0, additive)

- `ClusterOverview.openAlerts` gains `partial` (boolean, present and true only when it applies) and `missingServers` (array of `MissingServer`, sorted by id). The three numbers stay required.
- `ClusterSummary` gains the optional `openAlertsPartial` (boolean, present and true only when it applies); `openAlerts` stays an integer, now the sum.
- The descriptions of `getCluster`, `getClusterSummary`, `openAlerts` and `MissingServer` say that the counts span all servers and what `partial` means. No operation is added (346 operations, 272 paths).

## 5. Console and CLI

The banner under the top bar and the Dashboard use the counts. When `partial`, the banner "The count of open alerts may be incomplete" names the servers and the reasons (also when all counts that came are zero), and the Dashboard card "Open alerts" carries the same notice. A statistics-only account sees the total and "May be too low" when `openAlertsPartial`. The mock server counts open alerts per severity and follows `mockConfig.partial`.

`kingres-cli cluster status` prints `critical N, warning N, info N` and, when partial, `(partial: no count from SERVER)`; `--json` prints the answer as it came.

## 6. Tests

Go unit tests with a fake gatherer (all answer; a peer down, slow, refusing or answering something else is partial and named; this server's own count failing; no alert store; the summary for a statistics account; the gathered answer), the tally and the local store states in package `monitor` (open counted, acknowledged and resolved not), the contract tests, the CLI golden files and the console tests. A cluster test in `internal/clustertest` makes a follower raise a known alert with the fault hook `monitorDiskUsedPercent` (ADR 0065) and expects `GET /cluster` on the leader to count it; it needs WSL and runs in the heavy lane.
