-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_catch 1.1 (fixture of the tests of kingres_shard): the script has an error that it catches, which is a sub-transaction that aborts
\echo Use "CREATE EXTENSION kingres_fx_catch" to load this file. \quit

CREATE FUNCTION kingres_fx_catch.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.1'::text $$;
DO $$ BEGIN PERFORM 1 / 0; EXCEPTION WHEN division_by_zero THEN NULL; END $$;
