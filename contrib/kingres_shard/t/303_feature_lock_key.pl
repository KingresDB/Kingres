# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/303_feature_lock_key.pl: the lock that orders the actions that use a feature against the operations on a listed extension is not a
# lock that a login can take (review of phase 15, M1).  Any role may run pg_advisory_lock(int, int); a login that held the old key stalled
# create_distributed_table, move_bucket, split_bucket and every CREATE / DROP EXTENSION of the database without limit.  Two sessions:
# one holds the key (as a plain role), the other must go on; and a holder of the real lock makes a waiter fail with a clear error after
# a bounded wait, instead of hanging.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time sleep);
use KingresShardTest qw(run_sql start_psql finish_psql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('lk', 2);
my ($n1, $n2) = @nodes;
my $AT = chr(64);

$n1->safe_psql('postgres', q{CREATE ROLE lk_plain LOGIN});
$n1->safe_psql('postgres', q{CREATE TABLE public.lk_a (id int PRIMARY KEY); CREATE TABLE public.lk_b (id int PRIMARY KEY); CREATE SCHEMA lk_s});

sub key_held
{
	return $n1->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND classid = 1263353936 AND granted});
}

# --- a plain login holds the old key, exclusively and then shared: every action goes on
for my $variant ('pg_advisory_lock', 'pg_advisory_lock_shared')
{
	my $holder = start_psql($n1, qq{SET ROLE lk_plain; SELECT $variant(1263353936, 1), pg_sleep(25)});
	my $t = 0;
	while (key_held() < 1 && $t++ < 50) { sleep(0.1); }
	is(key_held(), '1', "$variant: a plain role holds the key that the old lock used");

	my $t0 = time();
	my ($rc, $out, $err) = run_sql($n1, q{SET statement_timeout = '6s'; SELECT kingres.switch_extension_on('kingres_fx_pure')});
	is($err, '', "$variant: CREATE of a listed extension is not stalled by it") or diag($err);
	is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), join(' ', ("1.0${AT}kingres_fx_pure") x 2), '... and is on every node');

	($rc, $out, $err) = run_sql($n1, q{SET statement_timeout = '6s'; SELECT kingres.create_distributed_table('public.lk_a', 'id', bucket_count => 6)});
	is($err, '', "$variant: create_distributed_table is not stalled") or diag($err);
	($rc, $out, $err) = run_sql($n1, q{SET statement_timeout = '6s'; SELECT kingres.create_reference_table('public.lk_b')});
	is($err, '', "$variant: create_reference_table is not stalled") or diag($err);
	$err = err_of($n1, q{SET statement_timeout = '6s'; SELECT kingres.distribute_schema('lk_s')});
	unlike($err, qr/statement timeout/, "$variant: distribute_schema gets past the guard (the sharding mode refuses it on its own)");
	$err = err_of($n1, q{SET statement_timeout = '6s'; SELECT kingres.move_bucket(99, 0, 1)});
	unlike($err, qr/statement timeout/, "$variant: move_bucket gets past the guard (it fails on its own arguments)");
	$err = err_of($n1, q{SET statement_timeout = '6s'; SELECT kingres.split_bucket(99, 0, 2)});
	unlike($err, qr/statement timeout/, "$variant: split_bucket gets past the guard (it fails on its own arguments)");

	($rc, $out, $err) = run_sql($n1, q{SET statement_timeout = '6s'; SELECT kingres.switch_extension_off('kingres_fx_pure')});
	is($err, '', "$variant: DROP of a listed extension is not stalled") or diag($err);
	is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), '- -', '... on every node');
	cmp_ok(time() - $t0, '<', 20, "$variant: all of it ran while the key was held");
	is(key_held(), '1', "$variant: the key is still held at the end");

	$n1->safe_psql('postgres', q{SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND classid = 1263353936 AND granted});
	finish_psql($holder);
	$n1->safe_psql('postgres', q{SELECT kingres.undistribute_table('public.lk_a'); SELECT kingres.undistribute_table('public.lk_b')});
}

# --- the lock itself: a role cannot take it exclusively
my $err = err_of($n1, q{SET ROLE lk_plain; SELECT kingres.internal_feature_lock(true, false)});
like($err, qr/ERROR:  42501: permission denied for function internal_feature_lock/, 'a role that runs no extension statement cannot take the exclusive feature lock');

# --- a holder of the real lock: the waiter fails after a bounded wait, with a clear error, and nothing is changed
my $holder = start_psql($n1, q{BEGIN; SELECT kingres.internal_feature_guard('sharding'); SELECT pg_sleep(8); COMMIT});
sleep(1);
my $t0 = time();
$err = err_of($n1, q{SET kingres_shard.feature_lock_timeout = 600; SELECT kingres.switch_extension_on('kingres_fx_pure')});
my $waited = time() - $t0;
like($err, qr/ERROR:  55P03: could not get the feature lock of this database within 600 ms/, 'an operation on an extension that cannot get the lock fails with lock_not_available');
like($err, qr/HINT:  Try again later; kingres_shard\.feature_lock_timeout/, '... and says what to do');
cmp_ok($waited, '<', 5, '... after a bounded wait');
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), '- -', '... nothing was created');
$err = err_of($n1, q{SET kingres_shard.feature_lock_timeout = 600; CREATE EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  55P03:/, 'the same for the statement');
$err = err_of($n1, q{SET lock_timeout = '300ms'; SELECT kingres.switch_extension_on('kingres_fx_pure')});
like($err, qr/ERROR:  55P03: could not get the feature lock of this database within 300 ms/, 'a smaller lock_timeout of the session applies');
($err) = (finish_psql($holder))[1];
is($err, '', 'the holder ended');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), join(' ', ("1.0${AT}kingres_fx_pure") x 2), 'with the lock free the operation goes through');

done_testing();
