-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- kingres_fx_am 1.0 (fixture of the tests of kingres_shard)
\echo Use "CREATE EXTENSION kingres_fx_am" to load this file. \quit

CREATE DOMAIN kingres_fx_am.kingres_fx_mood AS int;
CREATE TYPE kingres_fx_am.kingres_fx_other AS ENUM ('x', 'y');
CREATE ACCESS METHOD kingres_fx_btree TYPE INDEX HANDLER bthandler;
CREATE ACCESS METHOD kingres_fx_unlisted TYPE INDEX HANDLER bthandler;
CREATE OPERATOR CLASS kingres_fx_am.int4_ops DEFAULT FOR TYPE int4 USING kingres_fx_btree
    AS OPERATOR 1 <, OPERATOR 2 <=, OPERATOR 3 =, OPERATOR 4 >=, OPERATOR 5 >, FUNCTION 1 btint4cmp(int4, int4);
CREATE OPERATOR CLASS kingres_fx_am.int4_ops_u DEFAULT FOR TYPE int4 USING kingres_fx_unlisted
    AS OPERATOR 1 <, OPERATOR 2 <=, OPERATOR 3 =, OPERATOR 4 >=, OPERATOR 5 >, FUNCTION 1 btint4cmp(int4, int4);
CREATE FUNCTION kingres_fx_am.version() RETURNS text LANGUAGE sql IMMUTABLE AS $$ SELECT '1.0'::text $$;
