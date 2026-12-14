-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Q6, distinct count over one column.
SELECT count(DISTINCT l_partkey) AS parts FROM lineitem WHERE l_shipdate >= date '1996-01-01';
