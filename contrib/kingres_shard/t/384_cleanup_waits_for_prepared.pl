# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# t/384_cleanup_waits_for_prepared.pl
#
# The cleaning of a bucket move waits for the prepared transactions of the switch: while a transaction
# of the map group is still prepared on the source or the target, the old copy of the bucket must not
# be dropped (the orphan partitions do not exist before the participants of the switch have detached or
# attached).  The switch runs on the primary of the map group and names its transactions after its
# group: kingres_h<group>_... since 0.5 (kingres_g<group>_... in the first 0.5) and kingres_<node>_...
# in 0.4.  Up to 0.13 kingres.internal_continue_cleaning looked for the form of 0.4 only, so the wait
# never waited; 0.14 and later look for all three.  The recovery worker is off, so that nothing resolves the
# prepared transactions the test makes.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster);

my @nodes = make_cluster('cw', 3, logical => 1, recovery_interval => 0,
	extra => "kingres_shard.node_timeout = 3\nkingres_shard.move_cleanup_delay = 1\n");
my ($n1) = @nodes;
$n1->safe_psql('postgres', q{
	CREATE TABLE public.orders (id int PRIMARY KEY, customer int NOT NULL);
	SELECT kingres.create_distributed_table('public.orders', 'id', bucket_count => 6);
});
$n1->safe_psql('postgres', join('', map { "INSERT INTO public.orders VALUES ($_, $_ % 9);\n" } 1 .. 60));

my $grp = $n1->safe_psql('postgres',
	q{SELECT n.group_id FROM kingres.node n JOIN kingres.local_node l ON n.node_id = l.node_id});
my $nid = $n1->safe_psql('postgres', q{SELECT node_id FROM kingres.local_node});
is($grp, '0', 'the first node is the primary of the map group');

# A finished move whose old copy waits for its cleaning (no delay is waited for: the test forces it).
my $b = 0;
my $src = $n1->safe_psql('postgres', "SELECT group_id FROM kingres.bucket_map WHERE colocation_id = 1 AND bucket = $b");
my $tgt = ($src + 1) % 3;
$n1->safe_psql('postgres', "SET kingres_shard.move_cleanup_delay = '10min'; SELECT kingres.move_bucket(1, $b, $tgt)");
my $move = $n1->safe_psql('postgres', 'SELECT max(move_id) FROM kingres.bucket_move');
is($n1->safe_psql('postgres', "SELECT phase FROM kingres.bucket_move WHERE move_id = $move"), 'cleaning',
	'the move waits in the phase cleaning');

my %node = ($src => $nodes[$src], $tgt => $nodes[$tgt]);

sub orphans
{
	return $nodes[$src]->safe_psql('postgres',
		q{SELECT count(*) FROM pg_class WHERE relnamespace = 'kingres'::regnamespace AND relname LIKE 'orphan%'});
}

sub clean
{
	return $n1->safe_psql('postgres', "SELECT kingres.internal_continue_cleaning($move, true, true)");
}

sub hold
{
	my ($which, $gid) = @_;
	$node{$which}->safe_psql('postgres', "BEGIN; PREPARE TRANSACTION '$gid'");
}

sub release
{
	my ($which, $gid, $how) = @_;
	$node{$which}->safe_psql('postgres', "$how PREPARED '$gid'");
}

cmp_ok(orphans(), '>', 0, 'the old copy is on the source');

# Each name of the switch, held on the source or on the target, stops the cleaning (the form of 0.4 first: the move ends at the first call that does not
# wait, so on a version that ignores the newer forms only this first case is meaningful).
my @forms = (
	[ $src, "kingres_${nid}_999_4000000003_2", 'kingres_<node> (0.4), on the source' ],
	[ $src, "kingres_h${grp}_1_999_4000000001_2", 'kingres_h<group> (0.5 and later), on the source' ],
	[ $tgt, "kingres_g${grp}_1_999_4000000002_2", 'kingres_g<group> (the first 0.5), on the target' ],
);
for my $f (@forms)
{
	my ($where, $gid, $what) = @$f;
	hold($where, $gid);
	is(clean(), 'waiting', "a prepared transaction $what stops the cleaning");
	cmp_ok(orphans(), '>', 0, '... and the old copy is still there');
	is($n1->safe_psql('postgres', "SELECT phase FROM kingres.bucket_move WHERE move_id = $move"), 'cleaning',
		'... and the move is still cleaning');
	release($where, $gid, 'ROLLBACK');
}

# Transactions that are not ours, or of another group, do not stop it; the one of the switch does, until it is resolved.
hold($src, 'kingres_h7_1_999_4000000004_2');
hold($tgt, 'not_kingres_at_all');
hold($tgt, "kingres_h${grp}_1_999_4000000005_2");
is(clean(), 'waiting', 'the transaction of the switch stops the cleaning among others that do not');
cmp_ok(orphans(), '>', 0, '... and the old copy is still there');
release($tgt, "kingres_h${grp}_1_999_4000000005_2", 'COMMIT');
is(clean(), 'done', 'once it is resolved the cleaning goes on, whatever other transactions are prepared');
is(orphans(), '0', 'and the old copy is gone');
release($src, 'kingres_h7_1_999_4000000004_2', 'ROLLBACK');
release($tgt, 'not_kingres_at_all', 'ROLLBACK');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.orders'), '60', 'every row is still there once');

done_testing();
