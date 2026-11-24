-- sql/ext_registry.sql
--   The registry of phase 15 on one node (kingres_shard 0.10): what the view shows, the refusals at CREATE EXTENSION before any script runs
--   (KE001, KE002), the escape hatch for an extension that is not listed, the extensions of KingresDB itself, and the record of what is installed.
--
-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
SET search_path = public;
CREATE EXTENSION kingres_shard;

-- The registry that is shipped: the first release's extensions and the refused ones; no third-party extension.
SELECT name, status, placement, overlaps_with FROM kingres.supported_extensions ORDER BY name;
SELECT name, versions IS NOT NULL AS lists_versions FROM kingres.supported_extensions WHERE status = 'supported' ORDER BY name;
SELECT length(kingres.extension_registry_version()) AS revision_length;

-- Refusals, by SQLSTATE: the statement does nothing.
CREATE FUNCTION public.try_sql(stmt text) RETURNS text LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE stmt;
    RETURN 'ok';
EXCEPTION WHEN OTHERS THEN
    RETURN SQLSTATE || ': ' || SQLERRM;
END $$;
SELECT public.try_sql('CREATE EXTENSION pg_trgm');
SELECT public.try_sql('CREATE EXTENSION citus');
SELECT public.try_sql('CREATE EXTENSION timescaledb');
SELECT public.try_sql('CREATE EXTENSION citus_stat_statements');
SELECT split_part(public.try_sql('CREATE EXTENSION pg_stat_statements VERSION ''9.9'''), ':', 1) AS a_version_that_is_not_listed;
SELECT count(*) AS pg_trgm_installed FROM pg_extension WHERE extname = 'pg_trgm';

-- The functions that kingresd calls answer the same way.
SELECT public.try_sql('SELECT kingres.switch_extension_on(''pg_trgm'')');
SELECT public.try_sql('SELECT kingres.switch_extension_on(''pg_partman'')');
SELECT public.try_sql('SELECT kingres.switch_extension_on(''kingres_columnar'')');
SELECT public.try_sql('SELECT kingres.update_extension(''pg_stat_statements'', (SELECT default_version FROM pg_available_extensions WHERE name = ''pg_stat_statements''))');

-- The escape hatch: a superuser, an unlisted extension, this node only; a refused one never.
SET kingres_shard.allow_unlisted_extensions = on;
SELECT public.try_sql('CREATE EXTENSION pg_trgm');
SELECT public.try_sql('CREATE EXTENSION citus');
RESET kingres_shard.allow_unlisted_extensions;
SELECT name, version, state FROM kingres.extension_registry ORDER BY name;
DROP EXTENSION pg_trgm;
SELECT name, state FROM kingres.extension_registry ORDER BY name;

-- A listed extension: made by the statement and by the function, recorded, never with CASCADE.
SELECT public.try_sql('CREATE EXTENSION pg_stat_statements');
SELECT name, state, locks FROM kingres.extension_registry ORDER BY name;
SELECT public.try_sql('DROP EXTENSION pg_stat_statements CASCADE');
SELECT public.try_sql('SELECT kingres.switch_extension_off(''pg_stat_statements'')');
SELECT name FROM kingres.extension_registry ORDER BY name;
SELECT jsonb_pretty(kingres.switch_extension_on('pg_stat_statements') - 'version');
SELECT public.try_sql('SELECT kingres.switch_extension_off(''pg_stat_statements'')');

-- The extensions of KingresDB are not recorded and not checked.
CREATE EXTENSION IF NOT EXISTS kingres_sketch;
SELECT count(*) AS own_extensions_in_the_registry FROM kingres.extension_registry WHERE name LIKE 'kingres\_%';
DROP EXTENSION kingres_sketch;

-- The features of a database that uses nothing.
SELECT feature, state, in_use_count FROM kingres.feature_set ORDER BY feature;
SELECT kingres.feature_locked('sharding') IS NULL AS sharding_free, kingres.feature_in_use('sharding') AS sharding_in_use;
SELECT public.try_sql('SELECT kingres.feature_in_use(''nothing'')');
DROP FUNCTION public.try_sql(text);
DROP EXTENSION kingres_shard;
