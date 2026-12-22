# contrib/kingres_timepart/t/015_dump_as_admin.pl
#
# A plain pg_dump of the whole database by an administrator of the cluster (release 0.6.0, found by an outside QA report): the role root_admin is a
# member of the cluster role kingres_admin, is not a superuser and is not a member of pg_read_all_data.  Version 0.5 stopped with
# "failed to get data for sequence timepart_run_data_run_id_seq", because the extension's configuration (three tables and the sequence behind
# run_id) was readable by the extension owner only.  Version 0.6 grants SELECT on those four objects to kingres_admin when that role exists.
#   A. a database whose extension was made when kingres_admin existed: the plain dump by root_admin succeeds, in the custom and the plain format, and
#      carries the policy and the history; a restore by a superuser gives them back and the numbering of runs goes on.
#   B. what the grant is not: nothing else is granted (no write privilege, no other role, no view or function change); a role outside kingres_admin
#      is refused as before (the sequence message of 0.5).
#   C. a database whose extension was made before the role existed (the role is made later) is refused as before; the grant by hand, which the README
#      gives, makes the dump work.
#   D. an upgrade of 0.5 to 0.6 does the same as the install.
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

my $node = PostgreSQL::Test::Cluster->new('dumpadm');
$node->init;
$node->append_conf('postgresql.conf', "kingres_timepart.trust_table_owners = on\n");
$node->start;

sub sq
{
	my ($db, $sql) = @_;
	return $node->safe_psql($db, "SET timezone = 'UTC'; $sql");
}

# C first: the extension is made before the role exists.
$node->safe_psql('postgres', 'CREATE DATABASE late');
$node->safe_psql('postgres', 'CREATE DATABASE old05');

sq('old05', q{CREATE EXTENSION kingres_timepart VERSION '0.5'});

sq('late', q{CREATE EXTENSION kingres_timepart});

# The cluster as the control plane makes it: the cluster role, the administrator that is a member of it, and a role that is a member of nothing.
$node->safe_psql('postgres', q{
CREATE ROLE kingres_admin NOLOGIN;
CREATE ROLE root_admin LOGIN IN ROLE kingres_admin;
CREATE ROLE outsider LOGIN;
CREATE DATABASE shop;
});

# The ordinary tables of the database are the administrator's to read, as they are in a cluster of KingresDB; the schema kingres is open to PUBLIC
# (kingres_columnar and kingres_ledger do that), so it is here too.
sub fill
{
	my ($db) = @_;
	sq($db, q{
GRANT USAGE ON SCHEMA kingres TO PUBLIC;
CREATE SCHEMA app;
CREATE TABLE app.ev (id int, ts timestamptz NOT NULL, v text) PARTITION BY RANGE (ts);
SELECT kingres.create_time_partitions('app.ev', '1 day', '2026-03-03 UTC', '2026-03-01 UTC');
INSERT INTO app.ev SELECT g, timestamptz '2026-03-01 UTC' + g * interval '3 hours', 'row ' || g FROM generate_series(0, 10) g;
SELECT kingres.timepart_set_policy('app.ev', '1 day', create_ahead => '3 days', retention => '5 days', run_every => '2 hours');
});
	$node->safe_psql($db, q{SET timezone = 'UTC'; CALL kingres.timepart_run('app.ev', '2026-03-04 12:00 UTC')});
	sq($db, q{GRANT USAGE ON SCHEMA app TO root_admin, outsider; GRANT SELECT ON ALL TABLES IN SCHEMA app TO root_admin, outsider});
}

# A: the extension was made with the role present.
sq('shop', q{CREATE EXTENSION kingres_timepart});
is(sq('shop', q{SELECT extversion FROM pg_extension WHERE extname = 'kingres_timepart'}), '0.6', 'A: the default version is 0.6');
fill('shop');

my $runs = sq('shop', 'SELECT count(*) FROM kingres.timepart_run');
cmp_ok($runs, '>', 0, 'A: the database has a history of runs');

my $dir = PostgreSQL::Test::Utils::tempdir();
$node->command_ok([ 'pg_dump', '-U', 'root_admin', '-Fc', '-f', "$dir/shop.dump", $node->connstr('shop') ],
	'A: plain pg_dump of the whole database by root_admin, custom format');
$node->command_ok([ 'pg_dump', '-U', 'root_admin', '-f', "$dir/shop.sql", $node->connstr('shop') ],
	'A: ... and the plain format');
$node->command_ok([ 'pg_dump', '-U', 'root_admin', '--data-only', '--inserts', '-f', '/dev/null', $node->connstr('shop') ],
	'A: ... and with INSERT statements');
my $sql = slurp_file("$dir/shop.sql");
like($sql, qr/COPY kingres\.timepart_policy_data /, 'A: the dump carries the policies');
like($sql, qr/COPY kingres\.timepart_run_data /, 'A: ... the history');
like($sql, qr/COPY kingres\.timepart_run_action_data /, 'A: ... the actions');
like($sql, qr/setval\('kingres\.timepart_run_data_run_id_seq'/, 'A: ... and the numbering of runs');

# The dump restores as a superuser (the restore needs one; see the README), and the numbering goes on.
$node->safe_psql('postgres', 'CREATE DATABASE shop2');
$node->command_ok([ 'pg_restore', '-d', $node->connstr('shop2'), "$dir/shop.dump" ], 'A: pg_restore by a superuser');
is(sq('shop2', 'SELECT count(*) FROM kingres.timepart_run'), $runs, 'A: the restored database has the same history');
is(sq('shop2', q{SELECT count(*) FROM kingres.timepart_policy WHERE table_name = 'ev'}), '1', 'A: ... and the policy');
cmp_ok(sq('shop2', q{SELECT nextval(pg_get_serial_sequence('kingres.timepart_run_data', 'run_id'))}), '>', $runs, 'A: ... and runs are numbered on');

# B: what the grant is not.
is(sq('shop', q{
SELECT string_agg(c.relname || ':' || has_table_privilege('kingres_admin', c.oid, 'SELECT')
       || has_table_privilege('kingres_admin', c.oid, 'INSERT') || has_table_privilege('kingres_admin', c.oid, 'UPDATE')
       || has_table_privilege('kingres_admin', c.oid, 'DELETE'), ' ' ORDER BY c.relname)
  FROM pg_class c WHERE c.relnamespace = 'kingres'::regnamespace AND c.relkind = 'r'}),
	'timepart_lock:falsefalsefalsefalse timepart_policy_data:truefalsefalsefalse timepart_policy_seal:falsefalsefalsefalse timepart_run_action_data:truefalsefalsefalse timepart_run_data:truefalsefalsefalse',
	'B: kingres_admin can read the three dumped tables and nothing else, and write nothing');
is(sq('shop', q{SELECT has_sequence_privilege('kingres_admin', pg_get_serial_sequence('kingres.timepart_run_data', 'run_id'), 'SELECT')::text
         || has_sequence_privilege('kingres_admin', pg_get_serial_sequence('kingres.timepart_run_data', 'run_id'), 'UPDATE')::text
         || has_sequence_privilege('kingres_admin', pg_get_serial_sequence('kingres.timepart_run_data', 'run_id'), 'USAGE')::text}),
	'truefalsefalse', 'B: ... the sequence is read, not moved');
is(sq('shop', q{SELECT count(*) FROM pg_class c WHERE c.relnamespace = 'kingres'::regnamespace AND c.relkind IN ('r', 'S')
                  AND (has_table_privilege('outsider', c.oid, 'SELECT') OR has_table_privilege('public', c.oid, 'SELECT')) AND c.relkind = 'r'
                  AND c.relname IN ('timepart_policy_data', 'timepart_run_data', 'timepart_run_action_data', 'timepart_lock', 'timepart_policy_seal')}),
	'0', 'B: no other role and not PUBLIC can read the base tables');
$node->command_fails_like([ 'pg_dump', '-U', 'outsider', '-f', '/dev/null', $node->connstr('shop') ],
	qr/failed to get data for sequence|permission denied/, 'B: a role that is not a member of kingres_admin is refused as before');

# C: the extension was made before the role existed.
fill('late');
$node->command_fails_like([ 'pg_dump', '-U', 'root_admin', '-f', '/dev/null', $node->connstr('late') ],
	qr/failed to get data for sequence "timepart_run_data_run_id_seq"/,
	'C: the role was made after the extension: the dump is refused as in 0.5, the grant is not made for a role that is made later');
sq('late', q{
GRANT SELECT ON kingres.timepart_policy_data, kingres.timepart_run_data, kingres.timepart_run_action_data TO kingres_admin;
GRANT SELECT ON SEQUENCE kingres.timepart_run_data_run_id_seq TO kingres_admin;
});
$node->command_ok([ 'pg_dump', '-U', 'root_admin', '-f', '/dev/null', $node->connstr('late') ], 'C: ... and the grant of the README makes it work');

# D: the update of 0.5 gives the same as the install.
fill('old05');
$node->command_fails_like([ 'pg_dump', '-U', 'root_admin', '-f', '/dev/null', $node->connstr('old05') ],
	qr/failed to get data for sequence/, 'D: a database at 0.5 is refused');
sq('old05', q{ALTER EXTENSION kingres_timepart UPDATE});
is(sq('old05', q{SELECT extversion FROM pg_extension WHERE extname = 'kingres_timepart'}), '0.6', 'D: updated to 0.6');
$node->command_ok([ 'pg_dump', '-U', 'root_admin', '-f', '/dev/null', $node->connstr('old05') ], 'D: ... and the dump works after the update');
is(sq('old05', q{SELECT string_agg(c.relname, ' ' ORDER BY c.relname) FROM pg_class c WHERE c.relnamespace = 'kingres'::regnamespace AND c.relkind = 'r'
                   AND has_table_privilege('kingres_admin', c.oid, 'SELECT')}),
	'timepart_policy_data timepart_run_action_data timepart_run_data', 'D: ... with the same three tables readable as after an install');

done_testing();
