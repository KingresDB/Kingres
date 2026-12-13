-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W4, path: colocated join whose rows come to the origin (an aggregate that cannot be split, a grouping that is not the distribution key). Fallback: the complete scan.
-- path: Pushed: join rows (on key)
-- switch: kingres_shard.enable_pushdown_join=off
-- vars: reg=5
\set reg random(1, 20)
SELECT c.segment, count(DISTINCT o.customer_id) AS customers, count(DISTINCT o.status) AS statuses FROM orders o JOIN customer c ON c.id = o.customer_id WHERE o.region_id = :reg GROUP BY c.segment ORDER BY 1;
