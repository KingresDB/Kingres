-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_node 1.0 to 1.1 (fixture of the tests of kingres_shard)
\echo Use "ALTER EXTENSION kingres_fx_node UPDATE TO '1.1'" to load this file. \quit

CREATE OR REPLACE FUNCTION kingres_fx_node.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.1'::text $$;
