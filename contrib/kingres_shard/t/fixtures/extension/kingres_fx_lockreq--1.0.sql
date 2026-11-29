-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_lockreq 1.0 (fixture of the tests of kingres_shard): requires an extension that locks features
\echo Use "CREATE EXTENSION kingres_fx_lockreq" to load this file. \quit

CREATE FUNCTION kingres_fx_lockreq.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.0'::text $$;
