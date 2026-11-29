# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/322_standby_feature_guards.pl: the guards of the feature locks work on a hot standby.  A server in recovery refuses the shared lock mode that the guard of an
# entry point takes, and a standby switches no feature on, so the guard takes no lock there: the sketch functions and aggregates, and the settings
# count_distinct_mode and shippable_extensions, work on a standby as they do on a primary (review of the fixes of p15-rest, N1).  The lock itself is still read:
# when the registry that the standby replicated says that a feature is locked, the standby refuses (KE007).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster make_standby run_sql wait_catchup);
use KingresExtTest qw(err_of);

my ($n1, $n2) = make_cluster('sf', 2, replication => 1);
$_->safe_psql('postgres', 'CREATE EXTENSION kingres_sketch') for ($n1, $n2);
my $sb = make_standby($n2, 'sf_s2');
wait_catchup($n2, $sb);
is($sb->safe_psql('postgres', 'SELECT pg_is_in_recovery()'), 't', 'the standby is in recovery');

my ($rc, $out, $err) = run_sql($sb, q{SELECT kingres_sketch.hll_cardinality(kingres_sketch.hll_add_agg(g)) FROM generate_series(1, 100) g});
is($rc, 0, 'a sketch aggregate runs on the standby') or diag($err);
cmp_ok($out, '>', 90, '... and gives the answer');
($rc, $out, $err) = run_sql($sb, q{SELECT kingres_sketch.hll_empty() IS NOT NULL, kingres_sketch.tdigest_empty() IS NOT NULL, kingres_sketch.topn_empty() IS NOT NULL});
is($rc, 0, 'the functions that start a sketch run on the standby') or diag($err);
($rc, $out, $err) = run_sql($sb, q{SET kingres_shard.count_distinct_mode = approximate; SHOW kingres_shard.count_distinct_mode});
is($rc, 0, 'SET kingres_shard.count_distinct_mode = approximate works on the standby') or diag($err);
($rc, $out, $err) = run_sql($sb, q{SET kingres_shard.shippable_extensions = 'all'; SHOW kingres_shard.shippable_extensions});
is($rc, 0, 'SET kingres_shard.shippable_extensions works on the standby') or diag($err);

# the lock that the standby replicated is still honoured
$n2->safe_psql('postgres', q{
	INSERT INTO kingres.extension_registry (name, version, schema_name, state, locks, lock_reason)
	VALUES ('kfx_sketch_lock', '1', 'public', 'managed', '{sketch}', 'test')});
wait_catchup($n2, $sb);
like(err_of($sb, q{SELECT kingres_sketch.hll_empty()}), qr/KE007/, 'a lock that the standby has replicated is honoured there');
$n2->safe_psql('postgres', q{DELETE FROM kingres.extension_registry WHERE name = 'kfx_sketch_lock'});
wait_catchup($n2, $sb);
is(err_of($sb, q{SELECT kingres_sketch.hll_empty() IS NOT NULL}), '', '... and goes with it');

done_testing();
