# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/376_av_sightings.pl: the table in which recovery remembers when it first saw the decision of a gid (design section 21.1, M-A) cannot starve recovery.
# The table is made small (kingres_shard.av_sightings = 16) and 40 decided transactions are held prepared at the participants (their origin is held after its commit):
# more gids than slots.  An entry younger than 2 * av_slop is never taken over, a gid that finds no slot waits and is recorded by a later pass, and every pass
# commits the gids whose wait is over, so all 40 are committed in a bounded number of passes.  A table that evicts the entry it needs next (the first form) never
# commits them while the backlog is above its size.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group run_sql prepared_count wait_prepared_count start_psql finish_psql);
use AvTest qw(av_configure av_enable);

my ($n1, $n2, $n3) = make_cluster('avs', 3, max_prepared => 100, extra => "kingres_shard.av_sightings = 16\n");
my @nodes = ($n1, $n2, $n3);

$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);
is($n1->safe_psql('postgres', q{SELECT current_setting('kingres_shard.av_sightings')}), '16', 'the table has 16 slots');

my $count = 40;
my @a = keys_of_group($n1, 1, 1, $count);
my @b = keys_of_group($n1, 1, 2, $count);
is(scalar(@a) + scalar(@b), 2 * $count, 'keys of two groups');
av_enable('record', 'autocommit', @nodes);
{
	my $rows = join(', ', map { "($_, 'old')" } (@a, @b));
	my ($rc, $out, $err) = run_sql($n1, "INSERT INTO public.kv VALUES $rows");
	is($err, '', 'the rows');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
}

# 40 transactions, each decided at its origin (node 1) and held before the second phase
my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_sight_$$";
append_to_file($gate, 'x');
my @writers;
for my $i (0 .. $count - 1)
{
	push @writers, start_psql($n1, "SET kingres_shard.fault_injection = 'after_commit:wait:$gate'; BEGIN; UPDATE public.kv SET val = 'new' WHERE id IN ($a[$i], $b[$i]); COMMIT;");
}
ok(wait_prepared_count($n2, $count), "$count decided transactions are held prepared on node 2");
ok(wait_prepared_count($n3, $count), '... and on node 3');

# the passes of recovery, spaced by more than av_slop (200 ms); every pass commits the gids whose wait is over
my $passes = 0;
while ($passes < 12 && (prepared_count($n2) ne '0' || prepared_count($n3) ne '0'))
{
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
	$passes++;
	select(undef, undef, undef, 0.5);
}
is(prepared_count($n2), '0', 'every transaction is committed on node 2');
is(prepared_count($n3), '0', 'and on node 3');
cmp_ok($passes, '<=', 8, "in a bounded number of passes ($passes for $count gids and 16 slots)");
is($n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE val = 'new'"), 2 * $count, 'all of them are visible');

unlink $gate;
finish_psql($_) for @writers;
done_testing();
