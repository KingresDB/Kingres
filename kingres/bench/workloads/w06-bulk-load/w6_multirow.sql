-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W6 (design 8.2): a multi-row INSERT of 1000 rows of the kv shape. Each client counts its own transactions (the variable n starts at 0 with -D n=0 and
-- is kept by the client), so the blocks of keys of different clients and of different transactions never meet.
\set n :n + 1
\set base :client_id * 1000000000 + :n * 1000
INSERT INTO kv2 SELECT (:base)::bigint + g, 0, repeat('x', 100) FROM generate_series(1, 1000) g;