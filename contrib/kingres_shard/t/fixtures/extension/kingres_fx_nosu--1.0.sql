-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_nosu 1.0 (fixture of the tests of kingres_shard): the script runs as the role and tries what only the event triggers may do
\echo Use "CREATE EXTENSION kingres_fx_nosu" to load this file. \quit

CREATE FUNCTION kingres_fx_nosu.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.0'::text $$;
SELECT kingres.internal_ext_apply('create', 'kingres_fx_nosu');
