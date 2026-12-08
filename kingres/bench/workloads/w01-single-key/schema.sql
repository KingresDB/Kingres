-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
-- W1 (design 8.2): the key-value table, identical on S1 to S4.
CREATE TABLE kv (id bigint PRIMARY KEY, v bigint NOT NULL, pad text NOT NULL);
