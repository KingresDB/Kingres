<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 00XX: A SERIALIZABLE transaction that works on several shard groups warns, or is refused

- Status: Accepted (owner decision of 2026-12-05 on issue 54: a setting with the values allow, warn and refuse, default warn)
- Date: 2026-12-05
- Source: [0031](0031-what-atomic-visibility-guarantees-and-what-it-does-not.md) (point 3 of the decision, the limits of atomic visibility), [../guide/limitations.md](../guide/limitations.md) ("`SERIALIZABLE` does not detect write skew across shard groups"), issue 54 (found in 0.2.3; the limit exists since 0.1.0)
- Note: `00XX` is a placeholder; the coordinator numbers this record at the merge.

## Context

PostgreSQL finds a serialization anomaly from the reads and writes that one node sees. The nodes of a cluster do not share them, so two `SERIALIZABLE` transactions that each read rows on two shard groups and write different rows can both commit a result that no serial order gives (write skew across groups). The limit was documented, but nothing told the application at run time. An application that chose `SERIALIZABLE` to be safe from write skew gets no safety across groups and no sign of it. A global conflict detector is a different project (see 0031); what can be done in a small release is to say so, and to let an operator stop it.

## Decision

1. **A setting `kingres_shard.serializable_across_groups`** with the values `allow` (nothing is done), `warn` (the default) and `refuse`.
2. **When it acts.** In a transaction whose isolation level is `SERIALIZABLE`, at the moment the work of a statement of a user reaches a **second shard group**. A group is reached through a remote session (a routed statement, a distributed scan, a fragment scan, a fan-out write, `COPY` and batched inserts: every call that opens the remote transaction of a user statement, in `node_conn.c` where the isolation level of the remote transaction is chosen) or on the node itself, when the executor of a statement opened a table of the user and the node holds a shard group (a hook at the start of the executor, after the plan is initialised and before it runs). **Any table of the user that is not a reference table counts as the local group**, distributed or not: a plain local table of a node that holds a shard group is data of that node. A local `COPY` into or out of a table does not go through the executor and is not noted (a `COPY (SELECT ...) TO` is). The remote sessions of `COPY` into a distributed table are. Reads and writes count alike: write skew needs reads. The local group and a remote group, and two remote groups, are two groups.
3. **`warn`: one `WARNING` for the transaction**, not one per statement (SQLSTATE 01000), naming both groups, with a detail that says what is lost and a hint that names the two workarounds and the setting. The transaction goes on.
4. **`refuse`: the statement that would reach the second group fails with SQLSTATE `0A000` (`feature_not_supported`)**, before anything is sent to that group from a remote session; for the local group the statement fails at the start of its executor, before it runs, so it returns no row, and a cursor counts when it is opened, not when it is fetched. The error is raised every time, so a refusal that an exception block or a savepoint caught is not followed by a statement that reaches the other group. The first group is remembered for the whole transaction, also after a rolled back sub-transaction (PostgreSQL keeps the reads of one too).
5. **Context `PGC_SUSET`.** An application role cannot lower what the operator set (a role that is not a superuser gets "permission denied to set parameter"). The operator sets it for a database or a role with `ALTER DATABASE ... SET` or `ALTER ROLE ... SET`, or for the server, and may let a role change it with `GRANT SET ON PARAMETER` (PostgreSQL 15 and later). A `USERSET` setting was refused: it would make `refuse` advice, not a rule. The cost is that an application cannot silence the `warn` default for itself; the operator does that by setting `allow`.
6. **Not counted.** Reference tables: a write goes to every node and every node then sees the same transactions, so no group is "second", and a reference table opened by the local executor is not a group. Statements inside a control call (`kingres.*` administration, which refuses `SERIALIZABLE` anyway), the propagation of DDL, the moves of buckets and the table operations (their own transactions and sessions), and the sessions that the control plane opens (it never runs `SERIALIZABLE`). The remote sessions that a node opens for a statement run at the isolation level of the origin; on the other node the statement sees one group and the setting has nothing to say.
7. **Out of scope.** `REPEATABLE READ` and `READ COMMITTED` are not looked at: their anomalies are not the ones that `SERIALIZABLE` promises to prevent, and the guide already says that no global snapshot exists. `EXPLAIN` without `ANALYZE` sends nothing and does not warn; `EXPLAIN ANALYZE` runs the statement and does. The two-phase commit of such a transaction is unchanged (it commits on all nodes or on none, as before); only write skew is the subject.
8. **No SQL change.** The setting is a setting of the library: no extension version, migration or REST contract changes. `kingres-cli` and the console are not affected (they never open a `SERIALIZABLE` transaction across groups; the operator sets the value with `ALTER DATABASE`, which the configuration page of the cluster does not reach).

## Consequences

- Existing applications keep working and get one `WARNING` in the transactions at risk. A log that collects warnings shows where the limit is touched.
- An operator who wants the guarantee, as far as it can be given, sets `refuse`; the application then has to keep the rows of one rule in one shard group, or write one common row (the two workarounds of the guide).
- The check says "the work reached two groups", not "the transaction is at risk": a transaction that only reads or only writes two groups, with no other transaction against it, would commit under a global detector too. The warning is deliberately conservative; the default is `warn` and not `refuse` for that reason.
- A statement that touches the local group and a remote one at once is refused when its remote part is opened or, if the local part is seen first, at the start of its executor; in both cases before it returns a row. "Group N after group M" names the order in which the work was noted: the order of the statements, and inside one statement the local group first.

## Alternatives considered

- **A global conflict detector** (exchange of the SIREAD information between nodes). Not chosen: it is the work of a distributed serializable layer, not of a point release.
- **`USERSET`.** Not chosen: see 5.
- **Refuse by default.** Not chosen: it would break applications that run today (the owner chose `warn`).
- **Count in the planner.** Not chosen: a statement planned once and run later (a prepared statement, a function) would be counted at the wrong time; the count is made where the work is sent.
