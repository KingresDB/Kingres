-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Q7, volume by month: an expression in the group key.
SELECT date_trunc('month', l_shipdate)::date AS month, avg(l_price) AS avg_price, count(*) AS n FROM lineitem GROUP BY 1 ORDER BY 1;
