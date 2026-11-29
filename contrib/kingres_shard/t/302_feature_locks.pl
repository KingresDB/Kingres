# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/302_feature_locks.pl: feature sets and mutual locks (design/extension-management-phase15.md, "Feature sets and mutual locks"):
# kingres.feature_set, KE006 at the switch-on of an extension whose needs-free feature is in use, KE007 at each entry point of kingres_shard
# while an extension locks the feature, the record on every node, the release at the switch-off, and a distribution that runs while an
# extension is being switched on.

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

my @nodes = ext_cluster('fl', 3);
my ($n1, $n2, $n3) = @nodes;

sub features
{
	my ($node) = @_;
	return $node->safe_psql('postgres', q{SELECT string_agg(feature || '=' || state || coalesce('/' || locked_by, ''), ' ' ORDER BY feature) FROM kingres.feature_set});
}

is(features($n1), 'columnar=free ledger=free moves=free pushdown=free sharding=free sketch=free timepart=free', 'a database that uses nothing has every feature free');
is($n1->safe_psql('postgres', q{SELECT kingres.feature_in_use('sharding')::text || ',' || coalesce(kingres.feature_locked('sharding'), '-')}), 'false,-', 'feature_in_use and feature_locked');

# --- KE006: the extension needs sharding free
$n1->safe_psql('postgres', q{CREATE TABLE public.fl_t (id int PRIMARY KEY, v int); SELECT kingres.create_distributed_table('public.fl_t', 'id', bucket_count => 6)});
like(features($n1), qr/sharding=in_use/, 'a distributed table puts sharding in use');
is($n1->safe_psql('postgres', q{SELECT in_use_count || ' ' || in_use_objects::text FROM kingres.feature_set WHERE feature = 'sharding'}), '1 {public.fl_t}', '... and names it');
my $err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
like($err, qr/ERROR:  KE006: extension kingres_fx_lock cannot be switched on: this database uses feature sharding \(1 in use\)/, 'KE006: switch-on is refused while the feature is in use');
like($err, qr/DETAIL:  public\.fl_t/, '... with the objects');
like($err, qr/HINT:  Undistribute/, '... and the remedy');
is(join(' ', map { ext_at($_, 'kingres_fx_lock') || '-' } @nodes), '- - -', 'nothing was created on any node');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_lock});
like($err, qr/ERROR:  KE006/, 'the statement is refused the same way');
is(join(' ', map { ext_at($_, 'kingres_fx_lock') || '-' } @nodes), '- - -', '... and rolled back');
$n1->safe_psql('postgres', q{SELECT kingres.undistribute_table('public.fl_t')});
is(features($n1), 'columnar=free ledger=free moves=free pushdown=free sharding=free sketch=free timepart=free', 'undistributed: free again');

# --- the lock
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
is(features($n1), 'columnar=free ledger=free moves=locked/kingres_fx_lock pushdown=free sharding=locked/kingres_fx_lock sketch=free timepart=free',
	'the extension locks sharding and moves');
is(features($n3), features($n1), '... on every node');
is(join(' ', map { reg_row($_, 'kingres_fx_lock') } @nodes), '1.0:managed 1.0:managed 1.0:managed', 'every node has its row');
like($n1->safe_psql('postgres', q{SELECT lock_reason FROM kingres.feature_set WHERE feature = 'sharding'}), qr/kingres_fx_lock/, 'the lock has a reason');
is($n1->safe_psql('postgres', q{SELECT kingres.feature_locked('moves')}), 'kingres_fx_lock', 'feature_locked names the extension');

$n1->safe_psql('postgres', q{CREATE SCHEMA fl_s});
my %entry = (
	'create_distributed_table' => q{SELECT kingres.create_distributed_table('public.fl_t', 'id', bucket_count => 6)},
	'create_distributed_table_concurrently' => q{SELECT kingres.create_distributed_table_concurrently('public.fl_t', 'id', bucket_count => 6)},
	'create_reference_table' => q{SELECT kingres.create_reference_table('public.fl_t')},
	'create_reference_table_concurrently' => q{SELECT kingres.create_reference_table_concurrently('public.fl_t')},
	'distribute_schema' => q{SELECT kingres.distribute_schema('fl_s')},
	'move_bucket' => q{SELECT kingres.move_bucket(1, 0, 1)},
	'split_bucket' => q{SELECT kingres.split_bucket(1, 0, 2)},
);
for my $name (sort keys %entry)
{
	$err = err_of($n1, $entry{$name});
	like($err, qr/ERROR:  KE007: feature (sharding|moves) is locked in this database by extension kingres_fx_lock/, "KE007 at $name");
}
like(err_of($n1, q{SELECT kingres.create_distributed_table('public.fl_t', 'id')}), qr/HINT:  Switch kingres_fx_lock off first/, 'the hint names what to do');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table}), '0', 'nothing was distributed');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_schema}), '0', 'no schema was distributed');
$n1->safe_psql('postgres', q{INSERT INTO public.fl_t VALUES (1, 1); CREATE TABLE public.fl_local (id int); INSERT INTO public.fl_local VALUES (1)});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.fl_t}), '1', 'a plain table works as before');
is($n1->safe_psql('postgres', q{SELECT kingres_fx_lock.version()}), '1.0', 'the extension works');

# a locked feature is also refused when the entry point is reached with another role
$n1->safe_psql('postgres', q{CREATE ROLE fl_other LOGIN SUPERUSER});
like(err_of($n1, q{SET ROLE fl_other; SELECT kingres.create_distributed_table('public.fl_t', 'id')}), qr/KE007/, 'the lock does not depend on the role');

# --- the lock goes with the extension
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_lock')});
is(features($n1), 'columnar=free ledger=free moves=free pushdown=free sharding=free sketch=free timepart=free', 'switched off: free again');
is(join('', map { reg_row($_, 'kingres_fx_lock') } @nodes), '', '... and the rows are gone');
$n1->safe_psql('postgres', q{SELECT kingres.create_distributed_table('public.fl_t', 'id', bucket_count => 6)});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table}), '1', 'the entry points work again');
$n1->safe_psql('postgres', q{SELECT kingres.undistribute_table('public.fl_t')});

# --- a distribution that runs while the extension is being switched on waits for it, and then finds the lock
$n1->safe_psql('postgres', q{CREATE TABLE public.fl_race (id int PRIMARY KEY)});
my $t0 = time();
my $a = start_psql($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lock'), pg_sleep(4)});
sleep(1.5);
my $b = start_psql($n1, q{SELECT kingres.create_distributed_table('public.fl_race', 'id', bucket_count => 6)});
my ($ao, $ae) = finish_psql($a);
my ($bo, $be) = finish_psql($b);
my $waited = time() - $t0;
is($ae, '', 'the switch-on ended well');
like($be, qr/feature sharding is locked in this database by extension kingres_fx_lock/, 'the distribution that waited for it was refused (KE007)');
cmp_ok($waited, '>=', 3.5, '... after it had waited for the switch-on to commit');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table}), '0', 'and nothing was distributed');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_lock')});

# --- an extension that locks nothing leaves the features alone
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
is(features($n1), 'columnar=free ledger=free moves=free pushdown=free sharding=free sketch=free timepart=free', 'kingres_fx_pure locks nothing');
$n1->safe_psql('postgres', q{SELECT kingres.create_distributed_table('public.fl_race', 'id', bucket_count => 6)});
like(features($n1), qr/sharding=in_use/, '... and the entry points work');
$err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
like($err, qr/KE006/, 'the lock extension is refused again while a table is distributed');

done_testing();
