-- SPDX-License-Identifier: AGPL-3.0-only
-- Portions Copyright (c) 2026, RooyeKhat Media Co
--
-- Atomic visibility of distributed transactions, increment P8-1 part 1: the objects that kingresd looks for exist,
-- the settings hash has the vector of the design, and the modes are accepted.
CREATE EXTENSION kingres_shard;

SELECT extversion = '0.90' AS version_is_the_placeholder FROM pg_extension WHERE extname = 'kingres_shard';

SELECT count(*) = 8 AS eight_functions
  FROM unnest(ARRAY['kingres.av_node_status()', 'kingres.av_metrics()', 'kingres.av_prepared(bigint)', 'kingres.av_set_mode(text,text)',
                    'kingres.av_set_window_action(text)', 'kingres.av_set_kill(boolean)', 'kingres.av_set_ready(boolean,text)',
                    'kingres.av_push_cluster(boolean,text,bigint,text)']) AS f
 WHERE to_regprocedure(f) IS NOT NULL;

SELECT count(*) = 4 AS four_tables
  FROM unnest(ARRAY['kingres.av_state', 'kingres.av_cluster', 'kingres.dtx_member', 'kingres.dtx_incident']) AS t
 WHERE to_regclass(t) IS NOT NULL;

SELECT kingres.internal_av_settings_hash(true, 1000, 500, 60000, 'rollback') = '4879fdc24305a6d2f7caa9c135f9a371' AS settings_hash_vector;

SELECT kingres.mono_us() > 0 AS clock_runs;

SELECT (SELECT mode FROM kingres.av_node_status()) = 'off' AS mode_is_off;

-- the mode record is accepted (the recording is built); the database is put back to off at once
DO $$
BEGIN
    PERFORM kingres.av_set_mode('record', 'autocommit');
    RAISE NOTICE 'accepted';
    PERFORM kingres.av_set_mode('off', 'autocommit');
END
$$;

DO $$
BEGIN
    PERFORM kingres.av_set_mode('sometimes', 'autocommit');
EXCEPTION WHEN invalid_parameter_value THEN
    RAISE NOTICE 'invalid';
END
$$;

SELECT has_function_privilege('public', 'kingres.av_node_status()', 'EXECUTE') AS public_can_execute;

DROP EXTENSION kingres_shard;
