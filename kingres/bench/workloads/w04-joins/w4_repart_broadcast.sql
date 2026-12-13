-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W4, path: repartitioned join, broadcast (the small table promo is sent whole to every group; its share is far below repartition_max_bytes). Fallback: the complete scan.
-- path: Repartition: promo broadcast
-- switch: kingres_shard.enable_repartition_join=off
-- vars: st=2 pid=200
-- small: kingres_shard.enable_repartition_join=force
-- small-path: Pushed: repartitioned join
\set st random(0, 4)
\set pid random(100, 1000)
SELECT p.pct, count(*) AS n, sum(o.amount) AS total FROM orders o JOIN promo p ON p.region_id = o.region_id WHERE o.status = :st AND p.id < :pid GROUP BY p.pct ORDER BY 1;
