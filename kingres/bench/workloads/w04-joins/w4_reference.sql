-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W4, path: join with a reference table (every group holds a copy; the join runs in the groups). Fallback: the complete scan.
-- path: Pushed: partial aggregate
-- switch: kingres_shard.enable_partial_aggregation=off kingres_shard.enable_pushdown_join=off
-- vars: st=2
\set st random(0, 4)
SELECT r.name, count(*) AS n, sum(o.amount) AS total FROM orders o JOIN region r ON r.id = o.region_id WHERE o.status = :st GROUP BY r.name ORDER BY 1;
