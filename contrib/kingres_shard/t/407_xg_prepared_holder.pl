# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/407_xg_prepared_holder.pl: a gate holder that is a PREPARED transaction (issue 99, ADR 0085, finding of the main session): a transaction that waits at the gate
# of a group while a prepared cross-group transaction holds it, and then goes on after COMMIT PREPARED or ROLLBACK PREPARED, ends as the design says (a fresh gate passes
# and sees the outcome; a late gate fails with 40001), never with an internal error such as XX000 "tuple concurrently updated".  Three nodes, group g on node g + 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql wait_waiter);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgp', 'enforce');
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
my $id = $k->{1}[0];

for my $outcome ('COMMIT', 'ROLLBACK')
{
	my $gid = "xgp_$outcome";
	# a prepared holder of the gate of group 1 that changed a row
	my $h = sess($n2);
	my ($o, $e) = xq($h, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); UPDATE public.kv SET val = val + 1 WHERE id = $id; PREPARE TRANSACTION '$gid';");
	is($e, '', "$outcome: the holder is prepared");
	$h->quit;
	is($n2->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '1', "$outcome: one prepared transaction");
	like($n2->safe_psql('postgres', 'SELECT in_doubt FROM kingres.xg_status()'), qr/\Q$gid\E/, "$outcome: xg_status names it as in doubt")
	  or diag($n2->safe_psql('postgres', q{SELECT l.locktype, l.relation::regclass, l.pid, l.granted, l.virtualtransaction, l.mode, p.gid, p.transaction FROM pg_locks l, pg_prepared_xacts p WHERE l.pid IS NULL}));

	# a fresh gate waits, then passes and sees the outcome
	my $w = start_psql($n1, "$SER $HINT SELECT 'val=' || val FROM public.kv WHERE id = $id; COMMIT;");
	ok(wait_waiter($n2), "$outcome: the transaction waits at the gate of the prepared holder");
	$n2->safe_psql('postgres', "$outcome PREPARED '$gid'");
	my ($out, $err) = finish_psql($w);
	unlike($err, qr/XX000|concurrently updated|ERROR/, "$outcome: the waiter has no internal error") or diag($err);
	my $want = $outcome eq 'COMMIT' ? 1001 : 1000;
	like($out, qr/val=$want/, "$outcome: and sees the outcome of the holder ($want)");

	# the late path: a snapshot on group 1 before the holder, the gate held by a prepared transaction, then the outcome
	$h = sess($n2);
	($o, $e) = xq($h, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); PREPARE TRANSACTION '${gid}_2';");
	is($e, '', "$outcome: a second prepared holder");
	$h->quit;
	my $q = sess($n1);
	($o, $e) = xqs($q, "$SER SELECT val FROM public.kv WHERE id = $id;");
	($o, $e) = xqs($q, "SELECT count(*) FROM public.kv WHERE id = $k->{0}[0];");
	like($e, qr/could not serialize access/, "$outcome: a late gate behind a prepared holder fails with 40001 at once");
	unlike($e, qr/XX000|concurrently updated/, "$outcome: and it is not an internal error");
	xq($q, 'ROLLBACK;');
	$n2->safe_psql('postgres', "$outcome PREPARED '${gid}_2'");
	# after the outcome a transaction whose snapshot is older than the holder's commit fails the check with 40001, one that is not older passes
	($o, $e) = xqs($q, "$SER SELECT val FROM public.kv WHERE id = $id;");
	$n2->safe_psql('postgres', 'SELECT 1');
	my $h2 = sess($n3);
	xq($h2, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); COMMIT;");
	$h2->quit;
	($o, $e) = xqs($q, "SELECT count(*) FROM public.kv WHERE id = $k->{2}[0];");
	unlike($e, qr/XX000|concurrently updated/, "$outcome: the check after a committed holder is not an internal error");
	xq($q, 'ROLLBACK;'); $q->quit;
	is($n2->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '0', "$outcome: nothing left prepared");
	$n1->safe_psql('postgres', "UPDATE public.kv SET val = 1000 WHERE id = $id");
}
done_testing();
