-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W4, path: closed colocated join (the groups run the whole statement, a closed aggregate by the distribution key). Fallback: the complete scan.
-- path: Pushed: closed aggregate (by key)
-- switch: kingres_shard.enable_pushdown_closed=off
-- vars: seg=3
\set seg random(0, 9)
SELECT c.id, count(*) AS n, sum(o.amount) AS total FROM orders o JOIN customer c ON c.id = o.customer_id WHERE c.segment = :seg GROUP BY c.id ORDER BY 3 DESC, 1 LIMIT 10;
