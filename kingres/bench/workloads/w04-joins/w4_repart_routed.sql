-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W4, path: repartitioned join, routed (the selected rows of ticket travel to the groups that hold the customers, by the join key). Fallback: the complete scan.
-- path: Repartition: ticket by customer_id
-- switch: kingres_shard.enable_repartition_join=off
-- vars: tmax=100000
-- small: kingres_shard.enable_repartition_join=force
-- small-path: Pushed: repartitioned join
\set tmax random(60000, 140000)
SELECT c.segment, count(*) AS n, sum(t.severity) AS severity FROM ticket t JOIN customer c ON c.id = t.customer_id WHERE t.severity >= 3 AND t.id < :tmax GROUP BY c.segment ORDER BY 1;
