-- SPDX-License-Identifier: AGPL-3.0-only
-- Copyright (c) 2026, RooyeKhat Media Co
--
-- table_lock.sql: pg_regress test of kingres_shard 0.11 (purpose below).
-- kingres.lock_table_everywhere() on a single node (phase 23, design/clone-snapshot-phase23.md 15.3): the refusals, the lock on this node, the
-- holders that are named, the privilege.  The lock on several nodes is t/370_lock_table_everywhere.pl.
-- It runs after schema_catalog, which leaves the extension installed and the cluster initialized on this node (the test before "upgrade" drops it).
\set SHOW_CONTEXT never
SET search_path = public;

CREATE TABLE lt1 (id int PRIMARY KEY, v text);
INSERT INTO lt1 VALUES (1, 'a');
CREATE TABLE lt_ref (id int PRIMARY KEY, v text);
SELECT kingres.create_reference_table('lt_ref');
CREATE TABLE lt_dist (id int PRIMARY KEY, v text);
SELECT kingres.create_distributed_table('lt_dist', 'id');
CREATE VIEW lt_view AS SELECT * FROM lt1;

-- The function is there, with its optional wait, and PUBLIC cannot run it.
SELECT p.proname, pg_get_function_identity_arguments(p.oid) AS args, p.prosecdef AS definer, p.provolatile
  FROM pg_proc p WHERE p.pronamespace = 'kingres'::regnamespace AND p.proname IN ('lock_table_everywhere', 'internal_try_lock_table') ORDER BY 1;
SELECT has_function_privilege('public', 'kingres.lock_table_everywhere(regclass, int)', 'EXECUTE') AS public_can_run;

-- Refused outside a transaction block: the locks would be released at once.
SELECT kingres.lock_table_everywhere('lt1');
SELECT kingres.lock_table_everywhere('lt_ref');

-- Refused for what is not a table, and for a wait that makes no sense.
BEGIN;
SELECT kingres.lock_table_everywhere('lt_view');
ROLLBACK;
BEGIN;
SELECT kingres.lock_table_everywhere('lt1', -1);
ROLLBACK;
BEGIN;
SELECT kingres.lock_table_everywhere(NULL);
ROLLBACK;

-- The lock is ACCESS EXCLUSIVE on the table and, for a distributed table, on its bucket partitions, held to the end of the transaction.
BEGIN;
SELECT kingres.lock_table_everywhere('lt1');
SELECT l.mode, l.granted FROM pg_locks l WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.relation = 'lt1'::regclass ORDER BY 1;
SELECT kingres.lock_table_everywhere('lt1');
COMMIT;
SELECT count(*) AS held_after_commit FROM pg_locks l WHERE l.pid = pg_backend_pid() AND l.relation = 'lt1'::regclass AND l.mode = 'AccessExclusiveLock';

BEGIN;
SELECT kingres.lock_table_everywhere('lt_dist');
SELECT count(*) AS partitions_locked FROM pg_locks l
 WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.mode = 'AccessExclusiveLock'
   AND l.relation IN (SELECT relid FROM pg_partition_tree('lt_dist'));
SELECT (SELECT count(*) FROM pg_partition_tree('lt_dist') WHERE isleaf) > 0 AS has_partitions;
ROLLBACK;

BEGIN;
SELECT kingres.lock_table_everywhere('lt_ref');
SELECT l.mode FROM pg_locks l WHERE l.pid = pg_backend_pid() AND l.locktype = 'relation' AND l.relation = 'lt_ref'::regclass AND l.mode = 'AccessExclusiveLock';
ROLLBACK;

-- The try function names nobody when it gets the lock, and the holders when it does not (another session is simulated by a second backend through dblink-free
-- means: the function is run for a table that this very session holds in a subtransaction, which a lock of the same session never refuses, so the
-- holder text is tested in t/370).
BEGIN;
SELECT kingres.internal_try_lock_table('lt1') IS NULL AS locked;
ROLLBACK;

-- The privilege is that of LOCK TABLE: a role that can only read the table is refused, a role that can update it is not.
CREATE ROLE lt_reader LOGIN;
CREATE ROLE lt_writer LOGIN;
GRANT USAGE ON SCHEMA public TO lt_reader, lt_writer;
GRANT SELECT ON lt1 TO lt_reader;
GRANT SELECT, UPDATE ON lt1 TO lt_writer;
GRANT EXECUTE ON FUNCTION kingres.lock_table_everywhere(regclass, int) TO lt_reader, lt_writer;
GRANT EXECUTE ON FUNCTION kingres.internal_try_lock_table(regclass) TO lt_reader, lt_writer;
SET ROLE lt_reader;
BEGIN;
SELECT kingres.lock_table_everywhere('lt1');
ROLLBACK;
RESET ROLE;
SET ROLE lt_writer;
BEGIN;
SELECT kingres.lock_table_everywhere('lt1');
ROLLBACK;
RESET ROLE;
REVOKE ALL ON lt1 FROM lt_reader, lt_writer;
REVOKE USAGE ON SCHEMA public FROM lt_reader, lt_writer;
REVOKE ALL ON FUNCTION kingres.lock_table_everywhere(regclass, int), kingres.internal_try_lock_table(regclass) FROM lt_reader, lt_writer;
DROP ROLE lt_reader;
DROP ROLE lt_writer;

DROP VIEW lt_view;
DROP TABLE lt1;
DROP TABLE lt_ref, lt_dist;
