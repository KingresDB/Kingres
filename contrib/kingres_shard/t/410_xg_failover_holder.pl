# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/410_xg_failover_holder.pl: F3 of the design (issue 99, ADR 0085, section 8): a prepared gate holder across the failover of its group's primary.  A prepared
# transaction that holds the gate of group 1 on node 2 is replicated to the synchronous standby; node 2 is stopped, the standby is promoted and registered; the
# gate must still be held on the new primary (the lock of the prepared transaction is restored at promotion), a cross-group transaction on group 1 waits for it, and
# when the holder is resolved there it goes on and sees the outcome.  A single scripted stop of one node; not a chaos run.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql wait_waiter make_standby register_standby wait_catchup set_sync promote_standby);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgf', 'enforce', replication => 1);
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
my $id = $k->{1}[0];

my $s2 = make_standby($n2, 'xgf_s2');
my $sid = register_standby($n1, $s2, 1);
set_sync($n2, $s2);
wait_catchup($n2, $s2);

{
	my $gid = 'xgf_commit';
	my $h = sess($n2);
	my ($o, $e) = xq($h, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); UPDATE public.kv SET val = val + 1 WHERE id = $id; PREPARE TRANSACTION '$gid';");
	is($e, '', 'the holder of the gate of group 1 is prepared on node 2');
	$h->quit;
	wait_catchup($n2, $s2);

	$n2->stop('immediate');
	promote_standby($s2);
	$n1->safe_psql('postgres', "SELECT kingres.promote_node($sid)");
	is($s2->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '1', 'the prepared holder is on the new primary');
	like($s2->safe_psql('postgres', 'SELECT in_doubt FROM kingres.xg_status()'), qr/\Q$gid\E/, 'and xg_status there names it as in doubt: the gate is still held');

	# a cross-group transaction on group 1 waits for it on the new primary
	my $w = start_psql($n1, "$SER $HINT SELECT 'val=' || val FROM public.kv WHERE id = $id; COMMIT;");
	ok(wait_waiter($s2), 'a cross-group transaction waits at the gate on the new primary');
	$s2->safe_psql('postgres', "COMMIT PREPARED '$gid'");
	my ($out, $err) = finish_psql($w);
	unlike($err, qr/ERROR/, 'it goes on once the holder is resolved') or diag($err);
	like($out, qr/val=1001/, 'and sees the committed outcome of the holder');
}
# F1 and F2 (review round 2): the gate of a prepared holder across a crash restart of its primary in place (F1), and across a restartpoint and restart of
# the standby followed by an immediate stop of the primary and a promotion (F2).  A second cluster, so that the first scenario above does not matter.
{
	my ($nodes2, $k2) = xg_cluster('xgf2', 'enforce', replication => 1, extra => "kingres_shard.xg_gate_timeout = 2000\n");
	my ($m1, $m2, $m3) = @$nodes2;
	my $id2 = $k2->{1}[0];
	my $t2 = make_standby($m2, 'xgf2_s2');
	my $sid2 = register_standby($m1, $t2, 1);
	set_sync($m2, $t2);
	wait_catchup($m2, $t2);
	my $h = sess($m2);
	my ($o, $e) = xq($h, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); UPDATE public.kv SET val = val + 1 WHERE id = $id2; PREPARE TRANSACTION 'xgf2_h';");
	is($e, '', 'F1: the holder is prepared on node 2');
	$h->quit;
	wait_catchup($m2, $t2);

	# F1: the primary crashes and restarts in place: the prepared holder still holds the gate, and a waiter ends at the bound as a 40001
	$m2->stop('immediate');
	$m2->start;
	like($m2->safe_psql('postgres', 'SELECT in_doubt FROM kingres.xg_status()'), qr/xgf2_h/, 'F1: after a crash restart in place the prepared holder still holds the gate');
	my $w = start_psql($m1, "$SER $HINT SELECT 'val=' || val FROM public.kv WHERE id = $id2; COMMIT;", "-v", "VERBOSITY=verbose");
	ok(wait_waiter($m2), 'F1: a cross-group transaction waits at the gate after the restart');
	my ($out, $err) = finish_psql($w);
	like($err, qr/ERROR:  40001:/, "F1: the waiter fails at the bound with 40001 ($err)");
	unlike($out, qr/val=/, 'F1: and reads nothing');

	# F2: a restartpoint on the standby, a restart of it, an immediate stop of the primary, a promotion
	$m2->safe_psql('postgres', 'CHECKPOINT');
	wait_catchup($m2, $t2);
	$t2->safe_psql('postgres', 'CHECKPOINT');
	$t2->restart;
	$m2->stop('immediate');
	promote_standby($t2);
	$m1->safe_psql('postgres', "SELECT kingres.promote_node($sid2)");
	is($t2->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '1', 'F2: the prepared holder is on the promoted standby');
	like($t2->safe_psql('postgres', 'SELECT in_doubt FROM kingres.xg_status()'), qr/xgf2_h/, 'F2: xg_status names it as in doubt');
	my ($rc, $lout, $lerr) = run_sql($t2, "BEGIN; SET LOCAL lock_timeout = '500ms'; LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; COMMIT;");
	like($lerr, qr/lock timeout|could not obtain|canceling/i, 'F2: the gate lock is really held (a direct lock attempt blocks)');
	$t2->safe_psql('postgres', "ROLLBACK PREPARED 'xgf2_h'");
}
done_testing();
