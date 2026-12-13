-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W4, a join that no path handles: the moved side of either table is above repartition_max_bytes, which the script
-- sets to its minimum of 1 MB for every run of it, so the complete scan answers it, which is the cost of the fallback itself. Both sides are filtered, so the scan moves about 1.3 million rows.
-- path: none
-- settings: kingres_shard.repartition_max_bytes=1MB
-- switch: kingres_shard.enable_pushdown=off
-- vars: st=2
\set st random(0, 4)
SELECT t.severity, count(*) AS n, sum(o.amount) AS total FROM orders o JOIN ticket t ON t.id = o.id WHERE o.status = :st AND t.severity <= 1 GROUP BY t.severity ORDER BY 1;
