-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Q1, pricing summary: grouped aggregates over the whole lineitem table.
SELECT l_returnflag, l_linestatus, sum(l_quantity) AS sum_qty, sum(l_price) AS sum_price, sum(l_price * (1 - l_discount)) AS sum_disc_price, count(*) AS n
FROM lineitem WHERE l_shipdate <= date '1998-09-01' GROUP BY 1, 2 ORDER BY 1, 2;
