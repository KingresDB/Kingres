# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/305_feature_lock_isolation.pl: the race guard of the feature locks (KE006 / KE007) holds under REPEATABLE READ and SERIALIZABLE
# (review of phase 15, M3).  The guard works because the statement after the lock wait reads what other sessions committed meanwhile; a
# transaction with one snapshot reads what was true before it waited.  Such a transaction is refused (25001) where it would read
# stale data, and works where it reads nothing that the lock protects.  Two sessions at each level.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(sleep);
use KingresShardTest qw(run_sql start_psql finish_psql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('fi', 2);
my ($n1, $n2) = @nodes;
my $AT = chr(64);

sub everywhere
{
	my ($name) = @_;
	return join(' ', map { ext_at($_, $name) || '-' } @nodes);
}

for my $level ('REPEATABLE READ', 'SERIALIZABLE')
{
	# --- an action that uses a feature, with an old snapshot, while an extension that locks the feature is switched on
	my $a = start_psql($n1, qq{BEGIN ISOLATION LEVEL $level; SELECT count(*) FROM kingres.extension_registry; SELECT pg_sleep(2.5); SELECT kingres.internal_feature_guard('sharding'); COMMIT});
	sleep(0.8);
	$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
	my ($ao, $ae) = finish_psql($a);
	like($ae, qr/must run in a READ COMMITTED transaction/, "$level: the guard of an action that waited with an old snapshot is refused, it does not run on a stale registry");
	unlike($ae, qr/KE007/, '... (it cannot tell whether the feature is locked, so it does not guess)');
	is(everywhere('kingres_fx_lock'), join(' ', ("1.0${AT}kingres_fx_lock") x 2), '... and the extension is switched on');
	# the same sequence in READ COMMITTED finds the lock
	like(err_of($n1, q{SELECT kingres.internal_feature_guard('sharding')}), qr/KE007/, 'READ COMMITTED: the guard finds the lock');
	$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_lock')});

	# --- an extension that needs a feature free, with an old snapshot, while a table is distributed
	$n1->safe_psql('postgres', qq{CREATE TABLE public.fi_t (id int PRIMARY KEY)});
	$a = start_psql($n1, qq{BEGIN ISOLATION LEVEL $level; SELECT count(*) FROM kingres.dist_table; SELECT pg_sleep(2.5); CREATE EXTENSION kingres_fx_lock; COMMIT});
	sleep(0.8);
	$n1->safe_psql('postgres', q{SELECT kingres.create_distributed_table('public.fi_t', 'id', bucket_count => 6)});
	($ao, $ae) = finish_psql($a);
	like($ae, qr/must run in a READ COMMITTED transaction/, "$level: CREATE EXTENSION of an extension that needs sharding free is refused when its snapshot cannot show the table that was distributed meanwhile");
	is(everywhere('kingres_fx_lock'), '- -', '... and nothing was created (the table is not turned into a locked feature in use)');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table}), '1', '... while the table is distributed');
	$n1->safe_psql('postgres', q{SELECT kingres.undistribute_table('public.fi_t'); DROP TABLE public.fi_t});

	# --- what reads nothing that the lock protects works at these levels
	$ae = err_of($n1, qq{BEGIN ISOLATION LEVEL $level; CREATE EXTENSION kingres_fx_pure; COMMIT});
	is($ae, '', "$level: an extension that needs no feature free is made as before") or diag($ae);
	is(everywhere('kingres_fx_pure'), join(' ', ("1.0${AT}kingres_fx_pure") x 2), '... on every node');
	$ae = err_of($n1, qq{BEGIN ISOLATION LEVEL $level; DROP EXTENSION kingres_fx_pure; COMMIT});
	is($ae, '', "$level: and dropped as before") or diag($ae);
	is(everywhere('kingres_fx_pure'), '- -', '... on every node');
}

# --- READ COMMITTED is what it was: the race of t/302 and the needs-free check work
$n1->safe_psql('postgres', q{CREATE TABLE public.fi_t (id int PRIMARY KEY); SELECT kingres.create_distributed_table('public.fi_t', 'id', bucket_count => 6)});
like(err_of($n1, q{CREATE EXTENSION kingres_fx_lock}), qr/KE006/, 'READ COMMITTED: KE006 as before');
$n1->safe_psql('postgres', q{SELECT kingres.undistribute_table('public.fi_t')});

done_testing();
