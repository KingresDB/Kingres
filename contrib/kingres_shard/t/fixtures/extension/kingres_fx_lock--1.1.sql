-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_lock 1.1 (fixture of the tests of kingres_shard)
\echo Use "CREATE EXTENSION kingres_fx_lock" to load this file. \quit

CREATE TABLE kingres_fx_lock.marker (id int PRIMARY KEY, note text);
CREATE FUNCTION kingres_fx_lock.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.1'::text $$;
CREATE TYPE kingres_fx_lock.shade AS ENUM ('light', 'dark', 'dim');
