# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/403_xg_deadlock.pl: spike S4 and test T1.8 of the plan: two cross-group transactions that take the gates of two groups in opposite orders
# (A: group 0 then group 1, B: group 1 then group 0, each started on its own node) wait for each other across nodes, which no single node's
# deadlock detector sees.  The bound is kingres_shard.xg_gate_timeout: at least one of them ends with 40001, no gate stays held, and a
# cross-group transaction that runs afterwards goes through.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql wait_waiter);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgd', 'enforce', extra => "kingres_shard.xg_gate_timeout = 2000\n");
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';

for my $round (1 .. 2)
{
	my $t0 = time;
	my $a = start_psql($n1, "$SER $HINT SELECT pg_sleep(1); SELECT 'a=' || count(*) FROM public.kv WHERE id = $k->{1}[0]; COMMIT;");
	my $b = start_psql($n2, "$SER $HINT SELECT pg_sleep(1); SELECT 'b=' || count(*) FROM public.kv WHERE id = $k->{0}[0]; COMMIT;");
	my ($oa, $ea) = finish_psql($a);
	my ($ob, $eb) = finish_psql($b);
	my $failed = ($ea =~ /could not serialize access|deadlock detected/ ? 1 : 0) + ($eb =~ /could not serialize access|deadlock detected/ ? 1 : 0);
	cmp_ok($failed, '>=', 1, "round $round: the two opposite orders do not both run (a: '$ea' b: '$eb')");
	my $ok = ($oa =~ /a=1/ ? 1 : 0) + ($ob =~ /b=1/ ? 1 : 0);
	cmp_ok($ok, '<=', 1, "round $round: at most one of them committed");
	cmp_ok(time - $t0, '<', 15, "round $round: and it did not hang");
	for my $n ($n1, $n2, $n3)
	{
		is($n->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE locktype = 'relation' AND granted AND relation = 'kingres.xg_gate'::regclass}), '0', "round $round: no gate left held on " . $n->name);
	}
}
my ($o, $e) = (sess($n1))->query("$SER $HINT SELECT count(*) FROM public.kv WHERE id IN ($k->{0}[0], $k->{1}[0], $k->{2}[0]); COMMIT;");
like($o, qr/3/, 'a cross-group transaction afterwards goes through');

done_testing();
