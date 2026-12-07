# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/370_av_interface.pl: atomic visibility of distributed transactions, increment P8-1 part 1 (design/phase8-av-seams.md): the objects that kingresd
# looks for, their result types, the clock and the boot id, the settings hash, the readiness and cluster state, the two instance settings, the mode and
# the privileges.  (Increment P8-1 rest took the lock of the mode at "off" away: the recording is built; t/371 tests it.)

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql);

my @nodes = make_cluster('av', 2);
my ($n1, $n2) = @nodes;

# --- the objects kingresd's capability check looks for, with the result text it compares (control-plane/internal/atomicvis/capability.go)
my %result = (
	'kingres.av_node_status()' => 'TABLE(version text, mode text, scope text, recording boolean, kill boolean, window_action text, dtx_window_ms bigint, av_slop_ms bigint, '
	  . 'dtx_member_retention_ms bigint, settings_hash text, group_ready boolean, ready_age_ms bigint, group_note text, cluster_ready boolean, expected_hash text, '
	  . 'catalog_version bigint, young boolean, clock_anomaly boolean, last_overrun_age_ms bigint, oldest_prepared_age_ms bigint, member_rows bigint, '
	  . 'decided_pending_age_ms bigint, incident_rows bigint)',
	'kingres.av_metrics()' => 'TABLE(name text, labels jsonb, value double precision)',
	'kingres.av_prepared(bigint)' => 'TABLE(gid text, age_ms bigint)',
	'kingres.av_set_mode(text,text)' => 'void',
	'kingres.av_set_window_action(text)' => 'void',
	'kingres.av_set_kill(boolean)' => 'void',
	'kingres.av_set_ready(boolean,text)' => 'void',
	'kingres.av_push_cluster(boolean,text,bigint,text)' => 'void',
);
for my $n (@nodes)
{
	for my $f (sort keys %result)
	{
		is($n->safe_psql('postgres', qq{SELECT pg_get_function_result(to_regprocedure('$f'))}), $result{$f}, $n->name . ": $f has the result text of the capability check");
	}
	for my $t (qw(av_state av_cluster dtx_member dtx_incident))
	{
		is($n->safe_psql('postgres', qq{SELECT to_regclass('kingres.$t') IS NOT NULL}), 't', $n->name . ": kingres.$t exists");
	}
	is($n->safe_psql('postgres', q{SELECT extversion FROM pg_extension WHERE extname = 'kingres_shard'}), '0.90', $n->name . ': the placeholder version of this increment');
}

# --- the clock and the boot id
my ($m1, $m2) = split /\|/, $n1->safe_psql('postgres', q{SELECT kingres.mono_us(), kingres.mono_us()});
cmp_ok($m2, '>=', $m1, 'mono_us does not go back');
my $boot = $n1->safe_psql('postgres', q{SELECT kingres.av_boot_id()});
cmp_ok($boot, '>', 0, 'the boot id is a positive number');
is($n1->safe_psql('postgres', q{SELECT kingres.av_boot_id()}), $boot, '... and the same in another session');
is($n2->safe_psql('postgres', q{SELECT kingres.av_boot_id() <> } . $boot), 't', '... and another on another node');
cmp_ok($n1->safe_psql('postgres', q{SELECT kingres.av_uptime_us()}), '>', 0, 'the library has been loaded for some time');

# --- the settings hash: the vector of design/phase8-av-seams.md section 3, the same as TestSettingsHashVector of kingresd
is($n1->safe_psql('postgres', q{SELECT kingres.internal_av_settings_hash(true, 1000, 500, 60000, 'rollback')}), '4879fdc24305a6d2f7caa9c135f9a371',
	'the settings hash of the design vector');
is($n1->safe_psql('postgres', q{SELECT settings_hash = kingres.internal_av_settings_hash(false, 1000, 500, 60000, 'count') FROM kingres.av_node_status()}), 't',
	'the status carries the hash of the settings in force (record off, the defaults)');

# --- the status of a node that has not been told anything
is($n1->safe_psql('postgres', q{SELECT mode || ',' || scope || ',' || recording || ',' || kill || ',' || window_action || ',' || dtx_window_ms || ',' || av_slop_ms
                                   || ',' || dtx_member_retention_ms || ',' || group_ready || ',' || ready_age_ms || ',' || cluster_ready || ',' || catalog_version
                                   || ',' || clock_anomaly || ',' || member_rows || ',' || incident_rows FROM kingres.av_node_status()}),
	'off,autocommit,false,false,count,1000,500,60000,false,0,false,0,false,0,0', 'the defaults of the status');
is($n1->safe_psql('postgres', q{SELECT oldest_prepared_age_ms IS NULL AND last_overrun_age_ms IS NULL AND decided_pending_age_ms IS NULL FROM kingres.av_node_status()}), 't',
	'nothing prepared, no overrun, nothing pending: NULL');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.av_metrics() WHERE name = 'dtx_member_rows'}), '1', 'the gauge of the member rows');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.av_metrics() WHERE name IN ('av_validations_total', 'av_statements_not_covered_total', 'av_errors_total', 'av_rounds_sum',
                                   'av_rounds_count', 'av_wait_seconds_sum', 'av_wait_seconds_count', 'av_shadow_violations_total', 'dtx_window_overrun_total')}), '19',
	'the 19 counter rows of seams document 2.2: 3 validations, 7 reasons, 3 errors, rounds and waits (2 each), shadow and overrun');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.av_metrics() WHERE name <> 'dtx_member_rows' AND value <> 0}), '0', 'every counter is 0 on a node that has done nothing');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.av_prepared(0)}), '0', 'no prepared transaction of the extension');
is($n1->safe_psql('postgres', q{SELECT young FROM kingres.av_node_status()}), 't', 'a node that has just started is young (Wt + dtx_window after the start of the instance)');

# --- the mode: the four modes are accepted (the recording is built, t/371)
my ($rc, $out, $err) = run_sql($n1, q{SELECT kingres.av_set_mode('sometimes', 'autocommit')}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/22023/, 'an unknown mode is invalid_parameter_value');
($rc, $out, $err) = run_sql($n1, q{SELECT kingres.av_set_mode('off', 'weekly')}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/22023/, 'an unknown scope too');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('record', 'autocommit')});
is($n1->safe_psql('postgres', q{SELECT mode || ',' || recording FROM kingres.av_node_status()}), 'record,true', 'the mode record is accepted and recording is on in a new session');
is($n1->safe_psql('postgres', q{SELECT settings_hash = kingres.internal_av_settings_hash(true, 1000, 500, 60000, 'count') FROM kingres.av_node_status()}), 't',
	'... and the settings hash says record=on');
is($n1->safe_psql('postgres', q{SELECT group_ready || ',' || group_note FROM kingres.av_node_status()}), 'false,recording changed', 'switching the recording on is a gap');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.av_metrics() WHERE name = 'dtx_commit_overrun_total'}), '1', 'and the counter of an origin that took longer than the window to its commit');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('observe', 'autocommit')});
($rc, $out, $err) = run_sql($n1, q{SELECT kingres.av_set_mode('enforce', 'autocommit')}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/55000.*needs kingres_shard.dtx_window_action = rollback/s, 'the mode enforce is refused while the window action of the node is count (C1)');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_window_action('rollback')});
ok($n1->poll_query_until('postgres', q{SELECT window_action = 'rollback' FROM kingres.av_node_status()}), 'the window action is rollback');
for my $m (qw(observe enforce record off))
{
	$n1->safe_psql('postgres', qq{SELECT kingres.av_set_mode('$m', 'autocommit')});
	is($n1->safe_psql('postgres', q{SELECT mode FROM kingres.av_node_status()}), $m, "the mode $m is set");
}
($rc, $out, $err) = run_sql($n1, q{ALTER DATABASE postgres SET kingres_shard.atomic_visibility = 'sometimes'}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/22023/, 'the setting itself knows the four modes only');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('off', 'statements')});
is($n1->safe_psql('postgres', q{SELECT scope FROM kingres.av_node_status()}), 'statements', 'off with another scope is accepted and is the scope of the next session');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('off', 'statements')});
$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('off', 'autocommit')});

# --- the readiness of the group of this node
is($n1->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'tested')}), '', 'av_set_ready(true) works on a node that has a group');
is($n1->safe_psql('postgres', q{SELECT group_ready || ',' || group_note FROM kingres.av_node_status()}), 'true,tested', 'ready, with its note');
$n1->safe_psql('postgres', q{SELECT pg_sleep(0.3)});
my $age1 = $n1->safe_psql('postgres', q{SELECT ready_age_ms FROM kingres.av_node_status()});
cmp_ok($age1, '>=', 250, 'the age is measured by the node and counts from the change');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'again')});
cmp_ok($n1->safe_psql('postgres', q{SELECT ready_age_ms FROM kingres.av_node_status()}), '>=', $age1, 'ready after ready changes nothing: the age keeps running');
is($n1->safe_psql('postgres', q{SELECT group_note FROM kingres.av_node_status()}), 'tested', '... and the note stays');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_ready(false, 'a gap')});
is($n1->safe_psql('postgres', q{SELECT group_ready || ',' || ready_age_ms || ',' || group_note FROM kingres.av_node_status()}), 'false,0,a gap', 'not ready: the age is 0');
$n1->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, '')});
is($n1->safe_psql('postgres', q{SELECT group_ready FROM kingres.av_node_status()}), 't', 'ready again');
$n1->safe_psql('postgres', q{SELECT kingres.av_reset_ready()});
is($n1->safe_psql('postgres', q{SELECT group_ready || ',' || group_note FROM kingres.av_node_status()}), 'false,reset by an operator', 'av_reset_ready (a superuser) marks the group not ready');
($rc, $out, $err) = run_sql($n1, q{SELECT kingres.av_set_ready(NULL, 'x')}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/22023/, 'ready must be true or false');

# --- the cluster state: written when the version is not lower than the stored one
$n1->safe_psql('postgres', q{SELECT kingres.av_push_cluster(true, 'abc', 5, 'first')});
is($n1->safe_psql('postgres', q{SELECT cluster_ready || ',' || expected_hash || ',' || catalog_version FROM kingres.av_node_status()}), 'true,abc,5', 'the cluster state is acknowledged by the status');
$n1->safe_psql('postgres', q{SELECT kingres.av_push_cluster(false, 'old', 4, 'older')});
is($n1->safe_psql('postgres', q{SELECT expected_hash || ',' || catalog_version FROM kingres.av_node_status()}), 'abc,5', 'a lower catalog version is ignored and the call succeeds');
$n1->safe_psql('postgres', q{SELECT kingres.av_push_cluster(false, 'same', 5, '')});
is($n1->safe_psql('postgres', q{SELECT cluster_ready || ',' || expected_hash FROM kingres.av_node_status()}), 'false,same', 'the same version is taken');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.av_cluster}), '1', 'one row');

# --- the two instance settings: ALTER SYSTEM and a reload, on any node
$n2->safe_psql('postgres', q{SELECT kingres.av_set_window_action('rollback')});
ok($n2->poll_query_until('postgres', q{SELECT window_action = 'rollback' FROM kingres.av_node_status()}), 'the window action is rollback after the reload');
$n2->safe_psql('postgres', q{SELECT kingres.av_set_window_action('rollback')});
$n2->safe_psql('postgres', q{SELECT kingres.av_set_window_action('count')});
ok($n2->poll_query_until('postgres', q{SELECT window_action = 'count' FROM kingres.av_node_status()}), '... and back');
($rc, $out, $err) = run_sql($n2, q{SELECT kingres.av_set_window_action('sometimes')}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/22023/, 'another action is invalid_parameter_value');
$n2->safe_psql('postgres', q{SELECT kingres.av_set_kill(true)});
ok($n2->poll_query_until('postgres', q{SELECT kill FROM kingres.av_node_status()}), 'the kill switch is on after the reload');
$n2->safe_psql('postgres', q{SELECT kingres.av_set_kill(false)});
ok($n2->poll_query_until('postgres', q{SELECT NOT kill FROM kingres.av_node_status()}), '... and off');
($rc, $out, $err) = run_sql($n2, q{BEGIN; SELECT kingres.av_set_kill(true); COMMIT;}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/25001.*cannot run inside a transaction block/s, 'the instance settings are refused inside a transaction block (review of p8-int, L4)');
($rc, $out, $err) = run_sql($n2, q{BEGIN; SELECT kingres.av_set_window_action('rollback'); ROLLBACK;}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/25001/, '... both of them');
is($n2->safe_psql('postgres', q{SELECT window_action || ',' || kill FROM kingres.av_node_status()}), 'count,false', '... and nothing changed');
$n2->restart;
is($n2->safe_psql('postgres', q{SELECT window_action || ',' || kill FROM kingres.av_node_status()}), 'count,false', 'the settings survive a restart as written');
isnt($n2->safe_psql('postgres', q{SELECT kingres.av_boot_id()}), $boot, 'a restart takes a new boot id');

# --- the privileges: nobody but a superuser
$n1->safe_psql('postgres', q{CREATE ROLE av_plain LOGIN});
for my $call ('SELECT * FROM kingres.av_node_status()', 'SELECT kingres.mono_us()', q{SELECT kingres.av_set_kill(true)}, q{SELECT kingres.av_set_ready(true, '')},
	q{SELECT kingres.av_reset_ready()}, q{SELECT * FROM kingres.av_prepared(0)}, 'SELECT * FROM kingres.av_state', 'SELECT * FROM kingres.dtx_member')
{
	($rc, $out, $err) = run_sql($n1, $call, extra_params => ['-U', 'av_plain', '-v', 'VERBOSITY=verbose']);
	like($err, qr/42501/, "a plain role is refused: $call");
}

done_testing();
