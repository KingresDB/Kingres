-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Q5, large orders: a grouped sum with HAVING, ordered, limited.
SELECT l_orderkey, sum(l_quantity) AS qty FROM lineitem GROUP BY l_orderkey HAVING sum(l_quantity) > 150 ORDER BY qty DESC, l_orderkey LIMIT 20;
