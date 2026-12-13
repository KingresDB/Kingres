-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Q3, shipping priority: a join of two colocated tables, grouped, ordered, limited.
SELECT l_orderkey, sum(l_price * (1 - l_discount)) AS revenue, o_orderdate
FROM orders JOIN lineitem ON l_orderkey = o_orderkey
WHERE o_orderdate < date '1995-03-15' AND l_shipdate > date '1995-03-15'
GROUP BY l_orderkey, o_orderdate ORDER BY revenue DESC, o_orderdate, l_orderkey LIMIT 10;
