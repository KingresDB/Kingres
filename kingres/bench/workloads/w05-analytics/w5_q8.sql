-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- Q8, a scan with a selective filter and no index.
SELECT count(*), sum(l_tax) FROM lineitem WHERE l_suppkey = 4242 OR l_partkey = 4242;
