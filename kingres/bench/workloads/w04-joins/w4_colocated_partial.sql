-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W4, path: colocated join with a partial aggregate (every group joins and aggregates what it holds, the origin combines). Fallback: the complete scan.
-- path: Pushed: partial aggregate
-- switch: kingres_shard.enable_partial_aggregation=off kingres_shard.enable_pushdown_join=off
-- vars: reg=5
\set reg random(1, 20)
SELECT c.segment, o.status, count(*) AS n, sum(o.amount) AS total FROM orders o JOIN customer c ON c.id = o.customer_id WHERE c.region_id = :reg GROUP BY c.segment, o.status ORDER BY 1, 2;
