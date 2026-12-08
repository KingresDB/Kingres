-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
\set id random(1, :rows)
SELECT v FROM kv WHERE id = :id;
