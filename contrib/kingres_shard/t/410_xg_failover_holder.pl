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
done_testing();
