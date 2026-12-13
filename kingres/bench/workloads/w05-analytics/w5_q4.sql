-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Q4, order priority: a count by group over orders.
SELECT o_priority, count(*) AS n FROM orders WHERE o_orderdate >= date '1993-07-01' AND o_orderdate < date '1993-10-01' GROUP BY 1 ORDER BY 1;
