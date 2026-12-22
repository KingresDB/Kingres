# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/409_xg_surface.pl: review findings of issue 99 (ADR 0085): M2 (a long statement does not kill a gated branch; a lost gated branch reaches the client as 40001),
# M4/T1.17 (every sender of a user statement gates its sessions: ungated_begins stays 0 for each), T1.15 (a SECURITY DEFINER function that reaches a node the
# transaction already uses under another role is refused).  Three nodes, group g on node g + 1; the sessions are on node 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql keys_of_group);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgu', 'enforce', extra => "kingres_shard.xg_idle_timeout = 2000\n");
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
my ($x0, $x1, $x2) = map { $k->{$_}[0] } (0, 1, 2);
sub rd { return "SELECT val FROM public.kv WHERE id = $_[0];"; }
sub ungated { return join(',', map { $_->safe_psql('postgres', 'SELECT ungated_begins FROM kingres.xg_status()') } @$nodes); }

# --- M2: a long statement on the origin does not end a gated branch ----------------------------------------------------------------------
{
	my $s = sess($n1);
	my ($o, $e) = xqs($s, "$SER $HINT " . rd($x1) . ' ' . rd($x2));
	is($e, '', 'M2: a cross-group transaction holds the gates of three groups');
	($o, $e) = xqs($s, 'SELECT pg_sleep(4);');
	is($e, '', 'M2: a statement that runs longer than xg_idle_timeout is not an idle transaction');
	($o, $e) = xqs($s, rd($x2));
	unlike($e, qr/ERROR|FATAL/, 'M2: the gated branch on group 2 is still there') or diag($e);
	($o, $e) = xqs($s, 'COMMIT;');
	unlike($e, qr/ERROR|FATAL/, 'M2: and the transaction commits') or diag($e);
	$s->quit;
}
# --- M2: a gated branch that is lost is a 40001 -------------------------------------------------------------------------------------------
{
	my $s = sess($n1);
	xqs($s, "$SER $HINT " . rd($x1) . ' ' . rd($x2));
	my $pid = $n3->safe_psql('postgres', q{SELECT l.pid FROM pg_locks l WHERE l.relation = 'kingres.xg_gate'::regclass AND l.granted AND l.pid IS NOT NULL LIMIT 1});
	ok($pid, 'M2: the branch of group 2 holds its gate on node 3');
	$n3->safe_psql('postgres', "SELECT pg_terminate_backend($pid)");
	sleep 1;
	my ($o, $e) = xqs($s, rd($x2));
	like($e, qr/could not serialize access/, 'M2: the lost gated branch reaches the client as 40001') or diag($e);
	xq($s, 'ROLLBACK;');
	$s->quit;
	is($n3->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE relation = 'kingres.xg_gate'::regclass AND granted}), '0', 'M2: no gate is left on node 3');
}
# --- T1.17: every sender gates its sessions -----------------------------------------------------------------------------------------------
{
	my ($n0, $nb) = (ungated(), 0);
	my @new = map { keys_of_group($n1, 1, $_, 6) } (0, 1, 2);
	my ($a, $b, $c) = ($new[5], $new[11], $new[17]);
	my %stmt = (
		'multi-row insert (the batch sender)' => "INSERT INTO public.kv VALUES ($a, 1), ($b, 1), ($c, 1);",
		'copy (the routed copy)'              => "COPY public.kv (id, val) FROM PROGRAM 'printf \"$a,1\\n$b,1\\n$c,1\\n\"' WITH (FORMAT csv);",
		'fan-out update'                      => "UPDATE public.kv SET val = val + 1;",
		'fan-out delete'                      => "DELETE FROM public.kv WHERE val < 0;",
		'scan of every group (fragments)'     => "SELECT count(*) FROM public.kv;",
		'aggregate'                           => "SELECT sum(val) FROM public.kv;",
		'self join (remote scan)'             => "SELECT count(*) FROM public.kv a JOIN public.kv b ON a.val = b.val;",
		'lock everywhere'                     => "SELECT kingres.lock_table_everywhere('public.kv');",
	);
	for my $name (sort keys %stmt)
	{
		my $s = sess($n1);
		my ($o, $e) = xqs($s, "$SER $HINT " . $stmt{$name});
		unlike($e, qr/ERROR|FATAL/, "T1.17: $name runs in an enforce transaction") or diag($e);
		xq($s, 'ROLLBACK;');
		$s->quit;
	}
	is(ungated(), $n0, 'T1.17: no session of a user statement began without its gate (ungated_begins unchanged on every node)');
}
# --- T1.15: two roles on one node ---------------------------------------------------------------------------------------------------------
{
	$n1->safe_psql('postgres', "CREATE FUNCTION public.rd1(int) RETURNS int LANGUAGE sql SECURITY DEFINER AS 'SELECT val FROM public.kv WHERE id = \$1'; GRANT EXECUTE ON FUNCTION public.rd1(int) TO app;");
	$_->safe_psql('postgres', 'GRANT kingres_cross_group TO app') for ($n1, $n2, $n3);
	my $s = sess($n1);
	xqs($s, 'SET ROLE app;');
	my ($o, $e) = xqs($s, "$SER $HINT " . rd($x1));
	is($e, '', 'T1.15: app reads group 1');
	($o, $e) = xqs($s, "SELECT public.rd1($x1);");
	like($e, qr/two roles on one node|feature_not_supported|cannot use two roles/, 'T1.15: the SECURITY DEFINER function that reaches the same node as its owner is refused (0A000)') or diag($e);
	xq($s, 'ROLLBACK;');
	$s->quit;
}
done_testing();
