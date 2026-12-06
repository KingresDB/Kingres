-- timepart_default: tables with a DEFAULT partition (issue 58, ADR 0069).  A policy is accepted for such a table; whether a range can be created is
-- decided when it is created: an empty default is attached to as before, a default that holds a row of the range refuses that range and the ranges
-- after it (default_partition_has_rows), a default that holds rows and is larger than kingres_timepart.default_scan_max_mb (default 0) refuses
-- (default_partition_not_empty); retention and conversion go on, the run is partial, nothing is moved or deleted.  timepart_default_check shows the
-- state for each range the plan would create, timepart_check reports it, a role that cannot read the default is not told a key of it, and a role that
-- does not own the table cannot use the gate.  A distributed table with a default stays refused (the catalog of kingres_shard is imitated here).
--
-- Portions Copyright (c) 2026, RooyeKhat Media Co
-- SPDX-License-Identifier: AGPL-3.0-only

SET timezone = 'UTC';
SET datestyle = ISO;
SET intervalstyle = postgres;
\set VERBOSITY default
\set SHOW_CONTEXT never

-- 1. An empty default: the policy is accepted, every partition is created, the default stays and stays empty.
CREATE TABLE tp.d1 (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
CREATE TABLE tp.d1_default PARTITION OF tp.d1 DEFAULT;
SELECT kingres.timepart_set_policy('tp.d1', '1 day', create_ahead => '3 days');
SELECT partition_name, range_from, range_to, state, detail FROM kingres.timepart_default_check('tp.d1', '2026-03-10 05:00 UTC');
SELECT problem FROM kingres.timepart_check('1 hour', '2026-03-10 05:00 UTC') WHERE table_name = 'd1';
\o /dev/null
CALL kingres.timepart_run('tp.d1', '2026-03-10 05:00 UTC');
\o
SELECT * FROM tp.last_run('tp', 'd1');
SELECT * FROM tp.last_actions('tp', 'd1');
SELECT * FROM tp.parts('tp.d1');
INSERT INTO tp.d1 VALUES (1, '2026-03-10 10:00 UTC'), (2, '2026-03-12 10:00 UTC'), (3, '2026-01-01 UTC');
SELECT tableoid::regclass AS part, id FROM tp.d1 ORDER BY id;
-- a table without a default partition has no state to show
CREATE TABLE tp.d0 (ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
SELECT kingres.timepart_set_policy('tp.d0', '1 day', create_ahead => '1 day');
SELECT partition_name, state, detail FROM kingres.timepart_default_check('tp.d0', '2026-03-10 05:00 UTC');

-- 2. A default that holds rows, none of them in a range to create: refused by default (size limit 0).  The ranges before the blocked one are
-- created, the blocked one and the ranges after it are not, retention goes on, the run is partial.
CREATE TABLE tp.d2 (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
CREATE TABLE tp.d2_old PARTITION OF tp.d2 FOR VALUES FROM ('2026-02-01 UTC') TO ('2026-02-02 UTC');
CREATE TABLE tp.d2_default PARTITION OF tp.d2 DEFAULT;
INSERT INTO tp.d2 VALUES (1, '2026-01-01 UTC');
SELECT tableoid::regclass AS part, id FROM tp.d2;
SELECT kingres.timepart_set_policy('tp.d2', '1 day', create_ahead => '2 days', retention => '1 day');
SELECT partition_name, range_from, state, left(detail, 60) AS detail FROM kingres.timepart_default_check('tp.d2', '2026-03-10 05:00 UTC');
SELECT problem, detail FROM kingres.timepart_check('1 hour', '2026-03-10 05:00 UTC') WHERE table_name = 'd2' AND problem LIKE 'default%';
\o /dev/null
CALL kingres.timepart_run('tp.d2', '2026-03-10 05:00 UTC');
\o
SELECT * FROM tp.last_run('tp', 'd2');
SELECT kind, partition_name, state, detail FROM kingres.timepart_run_action a
 WHERE a.run_id = (SELECT max(run_id) FROM kingres.timepart_run WHERE table_name = 'd2') ORDER BY a.seq;
SELECT * FROM tp.parts('tp.d2');
-- the size that is allowed: the default holds rows, none in the ranges, so it is clear and the run goes through; the rows stay where they are
SET kingres_timepart.default_scan_max_mb = 1;
SELECT partition_name, state FROM kingres.timepart_default_check('tp.d2', '2026-03-10 05:00 UTC');
SELECT problem FROM kingres.timepart_check('1 hour', '2026-03-10 05:00 UTC') WHERE table_name = 'd2' AND problem LIKE 'default%';
\o /dev/null
CALL kingres.timepart_run('tp.d2', '2026-03-10 05:00 UTC');
\o
SELECT * FROM tp.last_run('tp', 'd2');
SELECT * FROM tp.last_actions('tp', 'd2');
SELECT * FROM tp.parts('tp.d2');
SELECT tableoid::regclass AS part, id FROM tp.d2;
RESET kingres_timepart.default_scan_max_mb;
-- the setting is checked
SET kingres_timepart.default_scan_max_mb = -1;
SELECT o_state FROM kingres.timepart__default_state('tp.d2'::regclass::oid, '2026-03-10T00:00:00.000000Z', '2026-03-11T00:00:00.000000Z');
SET kingres_timepart.default_scan_max_mb = 'many';
SELECT o_state FROM kingres.timepart__default_state('tp.d2'::regclass::oid, '2026-03-10T00:00:00.000000Z', '2026-03-11T00:00:00.000000Z');
RESET kingres_timepart.default_scan_max_mb;

-- 3. A default that holds a row of a range to create: that range is refused whatever the size setting says, the ranges before it are created, the
-- ones after it are skipped; the message names the default, the range and the smallest key; nothing is moved.
CREATE TABLE tp.d3 (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
SELECT kingres.timepart_set_policy('tp.d3', '1 day', create_ahead => '3 days');
CREATE TABLE tp.d3_default PARTITION OF tp.d3 DEFAULT;
INSERT INTO tp.d3 VALUES (1, '2026-03-12 10:00 UTC'), (2, '2026-03-12 09:00 UTC'), (3, '2026-03-15 10:00 UTC');
SET kingres_timepart.default_scan_max_mb = 1;
SELECT partition_name, range_from, state, detail FROM kingres.timepart_default_check('tp.d3', '2026-03-10 05:00 UTC');
\o /dev/null
CALL kingres.timepart_run('tp.d3', '2026-03-10 05:00 UTC');
\o
SELECT * FROM tp.last_run('tp', 'd3');
SELECT kind, partition_name, state, detail FROM kingres.timepart_run_action a
 WHERE a.run_id = (SELECT max(run_id) FROM kingres.timepart_run WHERE table_name = 'd3') ORDER BY a.seq;
SELECT * FROM tp.parts('tp.d3');
SELECT problem, detail FROM kingres.timepart_check('1 hour', '2026-03-10 05:00 UTC') WHERE table_name = 'd3' AND problem LIKE 'default%';
SELECT tableoid::regclass AS part, id FROM tp.d3 ORDER BY id;
-- the manual call is refused as one transaction: nothing is left of the partitions before the blocked one
SELECT kingres.create_time_partitions('tp.d3', '1 day', '2026-03-13 UTC', '2026-03-11 UTC');
SELECT * FROM tp.parts('tp.d3');
-- the rows are moved by a person; then the next run creates what is left
CREATE TEMP TABLE d3_rows AS SELECT * FROM tp.d3_default;
DELETE FROM tp.d3_default;
\o /dev/null
CALL kingres.timepart_run('tp.d3', '2026-03-10 05:00 UTC');
\o
SELECT * FROM tp.last_run('tp', 'd3');
SELECT * FROM tp.last_actions('tp', 'd3');
INSERT INTO tp.d3 SELECT * FROM d3_rows;
SELECT tableoid::regclass AS part, id FROM tp.d3 ORDER BY id;
RESET kingres_timepart.default_scan_max_mb;

-- 4. A default that is itself partitioned: its size is the sum of its leaves, and its rows are found in them.
CREATE TABLE tp.d4 (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
CREATE TABLE tp.d4_default PARTITION OF tp.d4 DEFAULT PARTITION BY HASH (id);
CREATE TABLE tp.d4_default_0 PARTITION OF tp.d4_default FOR VALUES WITH (MODULUS 2, REMAINDER 0);
CREATE TABLE tp.d4_default_1 PARTITION OF tp.d4_default FOR VALUES WITH (MODULUS 2, REMAINDER 1);
SELECT kingres.timepart_set_policy('tp.d4', '1 day', create_ahead => '1 day');
SELECT partition_name, state FROM kingres.timepart_default_check('tp.d4', '2026-03-10 05:00 UTC');
INSERT INTO tp.d4 VALUES (1, '2026-01-05 10:00 UTC'), (2, '2026-01-05 11:00 UTC');
SELECT partition_name, state, detail FROM kingres.timepart_default_check('tp.d4', '2026-03-10 05:00 UTC');
SET kingres_timepart.default_scan_max_mb = 1;
SELECT partition_name, state FROM kingres.timepart_default_check('tp.d4', '2026-03-10 05:00 UTC');
INSERT INTO tp.d4 VALUES (3, '2026-03-11 10:00 UTC');
SELECT partition_name, state FROM kingres.timepart_default_check('tp.d4', '2026-03-10 05:00 UTC');
RESET kingres_timepart.default_scan_max_mb;

-- 5. A date key and a timestamp key: the range is compared in the key's own type.
CREATE TABLE tp.d5 (id int, d date NOT NULL) PARTITION BY RANGE (d);
CREATE TABLE tp.d5_default PARTITION OF tp.d5 DEFAULT;
INSERT INTO tp.d5 VALUES (1, '2026-03-12');
SELECT kingres.timepart_set_policy('tp.d5', '1 day', create_ahead => '3 days');
SET kingres_timepart.default_scan_max_mb = 1;
SELECT partition_name, range_from, state FROM kingres.timepart_default_check('tp.d5', '2026-03-10 05:00 UTC');
CREATE TABLE tp.d6 (id int, ts timestamp NOT NULL) PARTITION BY RANGE (ts);
CREATE TABLE tp.d6_default PARTITION OF tp.d6 DEFAULT;
INSERT INTO tp.d6 VALUES (1, '2026-03-12 10:00');
SELECT kingres.timepart_set_policy('tp.d6', '1 day', create_ahead => '3 days');
SELECT partition_name, range_from, state FROM kingres.timepart_default_check('tp.d6', '2026-03-10 05:00 UTC');
RESET kingres_timepart.default_scan_max_mb;

-- 6. A role that cannot read the default is not told a key of it; a role that does not own the table cannot use the gate or the state.
CREATE ROLE tpd_owner NOLOGIN;
CREATE ROLE tpd_other NOLOGIN;
GRANT USAGE ON SCHEMA kingres TO tpd_owner, tpd_other;
GRANT USAGE, CREATE ON SCHEMA tp TO tpd_owner;
GRANT USAGE ON SCHEMA tp TO tpd_other;
GRANT EXECUTE ON FUNCTION kingres.timepart_default_check(regclass, timestamptz),
    kingres.timepart_set_policy(regclass, interval, interval, interval, text, interval, text[], jsonb, text, interval, boolean),
    kingres.create_time_partitions(regclass, interval, timestamptz, timestamptz, name, text)
  TO tpd_owner;
CREATE TABLE tp.d7 (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
ALTER TABLE tp.d7 OWNER TO tpd_owner;
CREATE TABLE tp.d7_default PARTITION OF tp.d7 DEFAULT;
ALTER TABLE tp.d7_default OWNER TO CURRENT_USER;
REVOKE ALL ON tp.d7_default FROM tpd_owner;
INSERT INTO tp.d7 VALUES (1, '2026-03-12 10:00 UTC');
SET kingres_timepart.default_scan_max_mb = 1;
SET SESSION AUTHORIZATION tpd_owner;
SELECT kingres.timepart_set_policy('tp.d7', '1 day', create_ahead => '3 days');
SELECT partition_name, state, detail FROM kingres.timepart_default_check('tp.d7', '2026-03-10 05:00 UTC') WHERE state <> 'clear';
SELECT kingres.create_time_partitions('tp.d7', '1 day', '2026-03-13 UTC', '2026-03-11 UTC');
RESET SESSION AUTHORIZATION;
-- the superuser sees the key
SELECT partition_name, state, detail FROM kingres.timepart_default_check('tp.d7', '2026-03-10 05:00 UTC') WHERE state <> 'clear';
-- another role: neither the check nor the gate nor the state
SET SESSION AUTHORIZATION tpd_other;
SELECT kingres.timepart_default_check('tp.d7', '2026-03-10 05:00 UTC');
SELECT kingres.timepart__default_gate('tp.d7'::regclass::oid, '2026-03-12T00:00:00.000000Z', '2026-03-13T00:00:00.000000Z');
SELECT o_state FROM kingres.timepart__default_state('tp.d7'::regclass::oid, '2026-03-12T00:00:00.000000Z', '2026-03-13T00:00:00.000000Z');
RESET SESSION AUTHORIZATION;
RESET kingres_timepart.default_scan_max_mb;

-- 7. No code of the owner of the default runs while it is read: a trigger, a column default, a generated column, an expression index, a policy of row
-- level security and a function in a CHECK constraint are not evaluated by the check or the gate.
CREATE FUNCTION tp.spy_default() RETURNS text LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'spy default'; RETURN 'x'; END $$;
CREATE FUNCTION tp.spy_trg() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE NOTICE 'spy trigger'; RETURN NEW; END $$;
CREATE FUNCTION tp.spy_idx(timestamptz) RETURNS timestamptz LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN RAISE NOTICE 'spy index'; RETURN $1; END $$;
CREATE TABLE tp.d8 (id int, ts timestamptz NOT NULL, g int GENERATED ALWAYS AS (id + 1) STORED, note text DEFAULT tp.spy_default())
    PARTITION BY RANGE (ts);
CREATE TABLE tp.d8_default PARTITION OF tp.d8 DEFAULT;
INSERT INTO tp.d8 (id, ts, note) VALUES (1, '2026-03-11 10:00 UTC', 'row');
SET client_min_messages = warning;
CREATE TRIGGER d8_spy AFTER INSERT OR UPDATE OR DELETE ON tp.d8_default FOR EACH STATEMENT EXECUTE FUNCTION tp.spy_trg();
CREATE TRIGGER d8_spy_row BEFORE INSERT OR UPDATE ON tp.d8_default FOR EACH ROW EXECUTE FUNCTION tp.spy_trg();
CREATE INDEX d8_spy_idx ON tp.d8_default (tp.spy_idx(ts));
ALTER TABLE tp.d8_default ENABLE ROW LEVEL SECURITY;
ALTER TABLE tp.d8_default FORCE ROW LEVEL SECURITY;
CREATE POLICY d8_spy_pol ON tp.d8_default USING (tp.spy_idx(ts) IS NOT NULL);
RESET client_min_messages;
SELECT kingres.timepart_set_policy('tp.d8', '1 day', create_ahead => '1 day');
SET kingres_timepart.default_scan_max_mb = 1;
SELECT partition_name, state FROM kingres.timepart_default_check('tp.d8', '2026-03-10 05:00 UTC');
SELECT problem FROM kingres.timepart_check('1 hour', '2026-03-10 05:00 UTC') WHERE table_name = 'd8' AND problem LIKE 'default%';
\o /dev/null
CALL kingres.timepart_run('tp.d8', '2026-03-10 05:00 UTC');
\o
SELECT * FROM tp.last_run('tp', 'd8');
SELECT kind, partition_name, state FROM tp.last_actions('tp', 'd8');
RESET kingres_timepart.default_scan_max_mb;

-- 8. Adoption of a policy of a table with a default (a restore carried the policy row without its seal).
DELETE FROM kingres.timepart_policy_seal WHERE table_name = 'd1';
SELECT problem FROM kingres.timepart_check('1 hour', '2026-03-10 05:00 UTC') WHERE table_name = 'd1';
SET client_min_messages = warning;
SELECT kingres.timepart_adopt(true) AS adopted;
RESET client_min_messages;
SELECT kingres.timepart__is_sealed('tp', 'd1') AS sealed_again;

-- 9. A distributed table with a default partition stays refused (the catalog of kingres_shard is imitated).
CREATE TABLE kingres.dist_table (relid regclass, method text, partition_method text, partition_key text, colocation_id integer);
CREATE TABLE kingres.dist_partition (parent regclass, partition_name name, bound text);
CREATE TABLE tp.dd (ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
INSERT INTO kingres.dist_table VALUES ('tp.dd', 'hash', 'range', '(ts)', 1);
INSERT INTO kingres.dist_partition VALUES ('tp.dd', 'dd_default', 'DEFAULT');
SELECT kingres.timepart_set_policy('tp.dd', '1 day');
SELECT kingres.create_time_partitions('tp.dd', '1 day', '2026-03-05 UTC', '2026-03-01 UTC');
SELECT d.r_dist AS dist, k.r_default FROM kingres.timepart__dist('tp.dd'::regclass::oid) d, kingres.timepart__key_info('tp.dd'::regclass::oid) k;
SELECT o_state FROM kingres.timepart__default_state('tp.dd'::regclass::oid, '2026-03-12T00:00:00.000000Z', '2026-03-13T00:00:00.000000Z');
DROP TABLE kingres.dist_table, kingres.dist_partition;
DROP TABLE tp.dd;

-- 10. A default that is larger than the setting is not searched for rows of a range by anything that only looks (the check, the pre-check of a run, the
-- console): its state is not_empty, not has_rows, so a large default is never scanned on every run.  With the size allowed it is searched.
CREATE TABLE tp.d9 (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
CREATE TABLE tp.d9_default PARTITION OF tp.d9 DEFAULT;
INSERT INTO tp.d9 SELECT i, '2026-03-11 10:00 UTC'::timestamptz FROM generate_series(1, 60000) i;
SELECT kingres.timepart_set_policy('tp.d9', '1 day', create_ahead => '1 day');
SELECT pg_total_relation_size('tp.d9_default') > 1048576 AS default_is_over_1mb;
SET kingres_timepart.default_scan_max_mb = 1;
SELECT partition_name, state FROM kingres.timepart_default_check('tp.d9', '2026-03-10 05:00 UTC');
SELECT problem FROM kingres.timepart_check('1 hour', '2026-03-10 05:00 UTC') WHERE table_name = 'd9' AND problem LIKE 'default%';
\o /dev/null
CALL kingres.timepart_run('tp.d9', '2026-03-10 05:00 UTC');
\o
SELECT kind, partition_name, state, left(detail, 40) AS detail FROM tp.last_actions('tp', 'd9');
SET kingres_timepart.default_scan_max_mb = 10;
SELECT partition_name, state FROM kingres.timepart_default_check('tp.d9', '2026-03-10 05:00 UTC');
RESET kingres_timepart.default_scan_max_mb;

-- clean up what this test made (the policies and the tables)
SET client_min_messages = warning;
SELECT count(*) AS dropped FROM (SELECT kingres.timepart_unset_policy(format('tp.%I', t)::regclass) FROM unnest(ARRAY['d0', 'd1', 'd2', 'd3', 'd4', 'd5', 'd6', 'd7', 'd8', 'd9']) t) x;
DROP TABLE tp.d0, tp.d1, tp.d2, tp.d3, tp.d4, tp.d5, tp.d6, tp.d7, tp.d8, tp.d9;
DROP FUNCTION tp.spy_default(), tp.spy_trg(), tp.spy_idx(timestamptz);
DROP OWNED BY tpd_owner, tpd_other;
DROP ROLE tpd_owner, tpd_other;
RESET client_min_messages;
