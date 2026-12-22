# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/404_xg_reach.pl: which statements reach which gates in enforce mode (issue 99, ADR 0085; tests T1.10, T1.12, T1.17, T1.20, T1.23 and T1.24 of the plan):
# a write to a reference table, a statement that scans every group and a fan-out write take every gate, in ascending group order (the order that
# keeps two cross-group transactions from waiting for each other); every branch of a user statement is gated (the count of begins without a gate stays
# zero); kingres.xg_status() and kingres.xg_modes() show the state.  Three nodes, group g on node g + 1; the sessions are on node 1 with the hint.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgr', 'enforce');
my ($n1, $n2, $n3) = @$nodes;
$n1->safe_psql('postgres', q{CREATE TABLE public.rf (id int PRIMARY KEY, v text); SELECT kingres.create_reference_table('public.rf'); INSERT INTO public.rf VALUES (1, 'a');});
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE; SET LOCAL kingres_shard.cross_group = on;';
sub epochs { return join(',', map { $_->safe_psql('postgres', 'SELECT epoch FROM kingres.xg_gate') } @$nodes); }
sub ungated { return join(',', map { $_->safe_psql('postgres', 'SELECT ungated_begins FROM kingres.xg_status()') } @$nodes); }
# the order in which the gates were taken since $mark: the nodes, by the time of their LOCK TABLE line
sub gate_order
{
	my ($mark) = @_;
	my @hits;
	for my $n (@$nodes)
	{
		open(my $fh, '<', $n->logfile) or die;
		my $i = 0;
		while (my $l = <$fh>)
		{
			next unless $l =~ /^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+) .*xg_gate_lock IN EXCLUSIVE MODE/;
			push @hits, [ $1, $n->name ] if $l gt $mark;
		}
		close($fh);
	}
	return join(',', map { $_->[1] } sort { $a->[0] cmp $b->[0] } @hits);
}
sub stamp { my @t = localtime; return sprintf('%04d-%02d-%02d %02d:%02d:%02d', $t[5] + 1900, $t[4] + 1, $t[3], $t[2], $t[1], $t[0]); }
sub remote_names { return join(',', map { $_->name } @$nodes[1 .. 2]); }  # the local gate (group 0) is taken in process, by the hint, before any remote one: it has no statement in the log

is(ungated(), '0,0,0', 'no begin without a gate so far');
my $e0 = epochs();

# a write to a reference table: every group
{
	sleep 1; my $mark = stamp(); sleep 1;
	my $s = sess($n1);
	my ($o, $e) = xq($s, "$SER UPDATE public.rf SET v = 'b' WHERE id = 1; COMMIT;");
	is($e, '', 'a reference table write commits');
	is(gate_order($mark), remote_names(), 'T1.20: the gates of a reference table write were taken in ascending group order');
	isnt(epochs(), $e0, 'T1.10: the epochs moved');
	my @e = split /,/, epochs(); my @z = split /,/, $e0;
	ok($e[$_] > $z[$_], "T1.10/T1.23: the reference table write took the gate of group $_") for (0 .. 2);
	$s->quit;
}
# a scan of every group
{
	$e0 = epochs();
	sleep 1; my $mark = stamp(); sleep 1;
	my $s = sess($n1);
	my ($o, $e) = xqs($s, "$SER SELECT count(*) FROM public.kv; COMMIT;");
	is($e, '', 'a scan of every group runs');
	like($o, qr/12/, 'and sees the 12 rows');
	is(gate_order($mark), remote_names(), 'T1.20: a scan took the gates in ascending order');
	$s->quit;
}
# a fan-out write
{
	sleep 1; my $mark = stamp(); sleep 1;
	my $s = sess($n1);
	my ($o, $e) = xq($s, "$SER UPDATE public.kv SET val = val + 1; COMMIT;");
	is($e, '', 'a fan-out write commits');
	is(gate_order($mark), remote_names(), 'T1.20: a fan-out write took the gates in ascending order');
	is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.kv WHERE val = 1001'), '12', 'and changed every row');
	$s->quit;
}
# a read of a reference table alone stays on the local node
{
	$e0 = epochs();
	my $s = sess($n1);
	my ($o, $e) = xqs($s, "$SER SELECT v FROM public.rf; COMMIT;");
	is($e, '', 'a reference table read');
	$s->quit;
}
is(ungated(), '0,0,0', 'T1.12: no branch of a user statement began without a gate (ungated_begins stays 0)');

# the surface
{
	my @r = split /\|/, $n2->safe_psql('postgres', 'SELECT node_id, group_id, mode, epoch FROM kingres.xg_status()');
	is($r[2], 'enforce', 'xg_status shows the mode');
	is($r[1], '1', 'and the group of node 2');
	$n1->safe_psql('postgres', "CREATE ROLE mon LOGIN IN ROLE pg_monitor");
	my ($rc, $out, $err) = run_sql($n1, "SET ROLE mon; SELECT count(*) FROM kingres.xg_status(); SELECT count(*) FROM kingres.xg_modes();");
	is($rc, 0, 'a member of pg_monitor can read xg_status and xg_modes') or diag($err);
	($rc, $out, $err) = run_sql($n1, "SET ROLE app; SELECT * FROM kingres.xg_status();");
	like($err, qr/permission denied/, 'an application role cannot');
	is($n1->safe_psql('postgres', "SELECT mode FROM kingres.xg_modes() WHERE datname = 'postgres' AND rolname = '*'"), 'enforce', 'xg_modes shows the database value');
}
# a node whose gate objects are missing (an older extension version): the statement that reaches it is refused with 0A000
{
	$n3->safe_psql('postgres', 'ALTER VIEW kingres.xg_gate_lock RENAME TO xg_gate_lock_x');
	my $s = sess($n1);
	my ($o, $e) = xqs($s, "$SER SELECT count(*) FROM public.kv WHERE id = $k->{2}[0];");
	like($e, qr/gate objects of kingres_shard.serializable_across_groups = enforce do not exist on group 2/, 'a node without the gate objects refuses (0A000)');
	xq($s, 'ROLLBACK;');
	$s->quit;
	$n3->safe_psql('postgres', 'ALTER VIEW kingres.xg_gate_lock_x RENAME TO xg_gate_lock');
}

done_testing();
