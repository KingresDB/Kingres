-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_node 1.0 (fixture of the tests of kingres_shard)
\echo Use "CREATE EXTENSION kingres_fx_node" to load this file. \quit

CREATE TYPE kingres_fx_node.color AS ENUM ('red', 'blue');
CREATE ACCESS METHOD kingres_fx_node_am TYPE INDEX HANDLER bthandler;
CREATE OPERATOR CLASS kingres_fx_node.int4_ops DEFAULT FOR TYPE int4 USING kingres_fx_node_am
    AS OPERATOR 1 <, OPERATOR 2 <=, OPERATOR 3 =, OPERATOR 4 >=, OPERATOR 5 >, FUNCTION 1 btint4cmp(int4, int4);
CREATE FUNCTION kingres_fx_node.stamp() RETURNS int LANGUAGE sql VOLATILE AS $$ SELECT 7 $$;
CREATE FUNCTION kingres_fx_node.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.0'::text $$;
