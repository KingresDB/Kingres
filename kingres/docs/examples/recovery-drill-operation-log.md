<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Example: reconciling an operation log after a recovery drill (issue 118)

KingresDB records when the service recovered and when redundancy came back. It cannot see what a client saw. This example shows how a small
client that you run yourself, in an isolated test environment and never on production data, measures the part only a client can know, and how
it records the result with `kingres-cli recovery observe`. The data below are synthetic.

## The log

The client writes every operation twice: first to its own log (a local file, or a table of a database that the drill does not touch) with the
number it is about to use, then it sends the operation, then it writes the outcome.

| op | sent at | outcome | meaning |
|---|---|---|---|
| 4810 | 10:00:12 | `acked` | the database confirmed the commit |
| 4811 | 10:00:13 | `acked` | |
| 4812 | 10:00:14 | `acked` | the last acknowledged operation before the primary was stopped at 10:00:14.5 |
| 4813 | 10:00:15 | `failed` | the connection was refused; the client knows nothing was committed |
| 4814 | 10:00:16 | `unknown` | the connection broke while waiting for the commit; the client does not know |
| 4815 | 10:00:58 | `acked` | the first write that worked after the failover |

## The table

The operations that the client sent are rows of a table `drill_ops(op bigint primary key, payload text)`; each insert uses the operation number
as the key, so a repeat of an operation cannot make a duplicate.

## Reconciling after the drill

```sql
-- acknowledged operations that are missing from the data: a loss of acknowledged data
SELECT l.op FROM log l LEFT JOIN drill_ops d USING (op) WHERE l.outcome = 'acked' AND d.op IS NULL;

-- operations present in the data that the client never saw acknowledged: the outcome was unknown, or the client retried
SELECT d.op FROM drill_ops d LEFT JOIN log l USING (op) WHERE l.outcome IS DISTINCT FROM 'acked';
```

For the log above, an empty first query means no acknowledged operation was lost. Operation 4814 may or may not be present: both are correct,
because its outcome was unknown; the client must not count it either way. A row that appears twice cannot happen because the key is the
operation number.

## Recording what the client knows

```
kingres-cli recovery observe --subject failoverReport --id 41 --kind clientRead  --result pass --observed-at 2026-12-22T10:00:41Z --name "read through entry node 2"
kingres-cli recovery observe --subject failoverReport --id 41 --kind clientWrite --result pass --observed-at 2026-12-22T10:00:58Z --name "op 4815"
kingres-cli recovery observe --subject restore        --id 3  --kind lastConfirmedTransaction --observed-at 2026-12-22T10:00:14Z --name "op 4812"
kingres-cli recovery observe --subject restore        --id 3  --kind dataCheck --result pass --observed-at 2026-12-22T11:30:00Z --name "reconcile: no acknowledged operation missing"
kingres-cli failover recovery 41
kingres-cli backup restore drill 3
```

The failover report then shows `firstClientRead` and `firstClientWrite` with the source `external` and the times from the start of the
failover; the restore drill leaves `completedUnchecked` and becomes `passed` only after a check is recorded. The first failed request (10:00:15 in
the log) and the loss of acknowledged data are your own measurements; the product does not claim them.
