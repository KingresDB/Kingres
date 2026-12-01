-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_cascade2 1.0 to 1.1 (fixture of the tests of kingres_shard)
\echo Use "ALTER EXTENSION kingres_fx_cascade2 UPDATE TO '1.1'" to load this file. \quit

CREATE OR REPLACE FUNCTION kingres_fx_cascade2.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.1'::text $$;
