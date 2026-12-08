# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# t/371_copy_table_cut.pl
#
# kingres.copy_table_cut() and the held sessions under it (kingres_shard 0.11, phase 23, design/clone-snapshot-phase23.md 14.3, test T16) on a cluster of three nodes:
#   A. the copy: every node copies its own buckets into an empty table of the same colocation group, the rows are the rows of the source, the counts are reported
#      per node, the refusals (not distributed, not the same colocation group, a target that is not empty, not a superuser, a bad number of attempts);
#   B. the cut: under a multi-node write load whose total is invariant (a transfer between two rows on different nodes), the sum over each copy equals the
#      invariant, on every copy of a series;
#   C. a transaction whose second phase is left to recovery (a prepared transaction inside the barrier) ends the attempt instead of being half in the copy;
#   D. a second caller of the barrier invalidates the first cut, which is dropped and repeated, or ends with barrier_contended;
#   E. a failure leaves no barrier up and no held session behind; kingres.node_extension_versions() names every node.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use IPC::Run ();
use IPC::Cmd qw(can_run);
use KingresShardTest qw(make_cluster run_sql keys_of_group wait_for_fault_file start_psql finish_psql);

my ($n1, $n2, $n3) = make_cluster('cc', 3, replication => 1, max_prepared => 100, extra => "max_connections = 100\n");
my @nodes = ($n1, $n2, $n3);

sub barrier_active { return $_[0]->safe_psql('postgres', q{SELECT kingres.internal_restore_barrier('state')->>'active'}); }

$n1->safe_psql('postgres', q{
	CREATE TABLE public.src (id int PRIMARY KEY, v int);
	SELECT kingres.create_distributed_table('public.src', 'id', bucket_count => 12);
	INSERT INTO public.src SELECT g, g * 2 FROM generate_series(1, 300) g;
	CREATE TABLE public.snap (LIKE public.src EXCLUDING ALL);
	SELECT kingres.create_distributed_table('public.snap', 'id', colocate_with => 'public.src');
	CREATE TABLE public.other (id int PRIMARY KEY);
	SELECT kingres.create_distributed_table('public.other', 'id', bucket_count => 6);
	CREATE TABLE public.plain (id int, v int);
	CREATE ROLE cc_user LOGIN;
});

# ---------------------------------------------------------------------------
# A. the copy and its refusals
# ---------------------------------------------------------------------------
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.copy_table_cut('public.src', 'public.snap')}), '3', 'one row of the result per node');
is($n2->safe_psql('postgres', q{SELECT count(*) FROM public.snap}), '300', 'the snapshot holds every row (read from another node)');
is($n3->safe_psql('postgres', q{SELECT count(*) FROM public.src s JOIN public.snap t ON t.id = s.id AND t.v = s.v}), '300', 'the rows are the rows of the source');
for my $n (@nodes)
{
	is(barrier_active($n), 'false', 'no barrier is up on ' . $n->name);
	is($n->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE state = 'idle in transaction'}), '0', 'no session is left in a transaction on ' . $n->name);
}
{
	my ($rc, $out, $err) = run_sql($n1, q{SELECT * FROM kingres.copy_table_cut('public.src', 'public.snap')});
	isnt($rc, 0, 'a target that is not empty is refused');
	like($err, qr/is not empty on node/, '... and the message says so');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.snap}), '300', 'nothing was added');
	($rc, $out, $err) = run_sql($n1, q{SELECT * FROM kingres.copy_table_cut('public.src', 'public.other')});
	like($err, qr/same colocation group/, 'two colocation groups are refused');
	($rc, $out, $err) = run_sql($n1, q{SELECT * FROM kingres.copy_table_cut('public.src', 'public.plain')});
	like($err, qr/same colocation group/, 'a table that is not distributed is refused');
	($rc, $out, $err) = run_sql($n1, q{SELECT * FROM kingres.copy_table_cut('public.src', 'public.src')});
	like($err, qr/same colocation group/, 'a table cannot be copied into itself');
	($rc, $out, $err) = run_sql($n1, q{SELECT * FROM kingres.copy_table_cut('public.src', 'public.snap', 0)});
	like($err, qr/from 1 to 10/, 'a number of attempts below 1 is refused');
	($rc, $out, $err) = run_sql($n1, q{SET ROLE cc_user; SELECT * FROM kingres.copy_table_cut('public.src', 'public.snap')});
	like($err, qr/permission denied/, 'a role that is not a superuser cannot run it');
	($rc, $out, $err) = run_sql($n1, q{SET ROLE cc_user; SELECT kingres.internal_session_open(1)});
	like($err, qr/permission denied/, 'nor open a held session');
}
$n1->safe_psql('postgres', q{TRUNCATE public.snap});

# ---------------------------------------------------------------------------
# B. the cut under a load whose total is invariant
# ---------------------------------------------------------------------------
if (!can_run('pgbench'))
{
	note('pgbench is not installed: the cut under load is not run');
}
else
{
	# A transaction inserts two rows with the same txn on (usually) different nodes: +d and -d.  In every state that no distributed transaction is half in, each txn
	# has both rows or none and the sum of the deltas is 0; a cut that took one node before a commit and another after it would show a txn with one row.
	$n1->safe_psql('postgres', q{
		CREATE TABLE public.acct (id bigint, txn bigint, delta int);
		SELECT kingres.create_distributed_table('public.acct', 'id', bucket_count => 12);
		CREATE TABLE public.asnap (LIKE public.acct EXCLUDING ALL);
		SELECT kingres.create_distributed_table('public.asnap', 'id', colocate_with => 'public.acct');
	});
	my $dir = $PostgreSQL::Test::Utils::tmp_check;
	append_to_file("$dir/cc_txn.sql",
		"\\set a random(1, 100000000000000)\n\\set b random(100000000000001, 200000000000000)\n\\set d random(1, 50)\n"
		  . "BEGIN;\nINSERT INTO public.acct VALUES (:a, :a, :d);\nINSERT INTO public.acct VALUES (:b, :a, -:d);\nCOMMIT;\n");
	my ($out, $err) = ('', '');
	my $load = IPC::Run::start(
		[ 'pgbench', '-n', '-h', $n2->host, '-p', $n2->port, '-c', 6, '-j', 2, '-T', 25, '-f', "$dir/cc_txn.sql", 'postgres' ],
		'>', \$out, '2>', \$err);
	ok($n1->poll_query_until('postgres', 'SELECT count(*) >= 100 FROM public.acct'), 'the load is running');
	my $ok = 0;
	my $series = 12;
	for my $k (1 .. $series)
	{
		$n1->safe_psql('postgres', q{TRUNCATE public.asnap});
		my ($rc, $o, $e) = run_sql($n1, q{SELECT sum(rows_copied) FROM kingres.copy_table_cut('public.acct', 'public.asnap', 5)});
		if ($rc != 0)
		{
			diag($e);
			next;
		}
		my $half = $n3->safe_psql('postgres', q{SELECT count(*) FROM (SELECT txn FROM public.asnap GROUP BY txn HAVING count(*) <> 2) s});
		my $sum = $n3->safe_psql('postgres', q{SELECT coalesce(sum(delta), 0) FROM public.asnap});
		my $rows = $n3->safe_psql('postgres', q{SELECT count(*) FROM public.asnap});
		$ok++ if $half eq '0' && $sum eq '0' && $rows eq $o && $rows >= 20;
		is($half, '0', "copy $k: no transaction is half in the copy");
		is($sum, '0', "copy $k: the deltas of the copy sum to zero");
	}
	$load->finish;
	is($ok, $series, 'every copy of the series is a consistent cut, with rows in it');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM (SELECT txn FROM public.acct GROUP BY txn HAVING count(*) <> 2) s}), '0', 'the source has no half transaction after the load');
	for my $n (@nodes)
	{
		is(barrier_active($n), 'false', 'no barrier is left up on ' . $n->name);
	}
}

# ---------------------------------------------------------------------------
# C. a prepared transaction of the database inside the barrier ends the attempt
# ---------------------------------------------------------------------------
{
	# A transaction that is prepared on node 2 and left there: the commit waits at the point after the local commit of the first node (fault point "after_commit").
	my ($ka) = keys_of_group($n1, 1, 0, 1, 2000);
	my ($kb) = keys_of_group($n1, 1, 1, 1, 2000);
	my $tmp = $PostgreSQL::Test::Utils::tmp_check;
	my $g1 = "$tmp/gate_cc1";
	append_to_file($g1, 'x');
	my $t1 = start_psql($n1,
		"SET kingres_shard.fault_injection = 'after_commit:wait:$g1'; BEGIN; "
		  . "INSERT INTO public.src VALUES ($ka, 1); INSERT INTO public.src VALUES ($kb, 1); COMMIT;");
	ok(wait_for_fault_file("$g1.reached", 60), 'a transaction is between its local commit and COMMIT PREPARED');
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM pg_prepared_xacts}), '1', 'it is prepared on node 2');
	$n1->safe_psql('postgres', q{TRUNCATE public.snap});
	# One attempt: the barrier waits for the transaction in its second phase, which the gate holds, so the call times out in the wait of the barrier.
	my ($rc, $o, $e) = run_sql($n1, q{SET kingres_shard.node_timeout = 2; SELECT * FROM kingres.copy_table_cut('public.src', 'public.snap', 1)});
	isnt($rc, 0, 'the copy does not go on while a transaction is half way through its commit');
	like($e, qr/in_doubt_transactions/, '... and says in_doubt_transactions');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.snap}), '0', 'nothing was copied');
	for my $n (@nodes) { is(barrier_active($n), 'false', 'the barrier is down on ' . $n->name . ' after the failure'); }
	unlink $g1;
	finish_psql($t1);
	$n1->safe_psql('postgres', q{SELECT kingres.recover_prepared_transactions()});
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.copy_table_cut('public.src', 'public.snap', 1)}), '3', 'once the transaction is over the copy works');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.snap}), '302', 'and has its rows');
	$n1->safe_psql('postgres', q{TRUNCATE public.snap});

	# A prepared transaction that nothing is in flight for (its second phase was left to recovery, or it is not the extension's): it is over for the barrier, so only the
	# look inside the barrier finds it.  Every attempt finds it, and the call ends with in_doubt_transactions and nothing copied.
	$n2->safe_psql('postgres', q{BEGIN; SELECT 1; PREPARE TRANSACTION 'cc_manual'});
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM pg_prepared_xacts}), '1', 'a prepared transaction is left on node 2');
	($rc, $o, $e) = run_sql($n1, q{SELECT * FROM kingres.copy_table_cut('public.src', 'public.snap', 2)});
	isnt($rc, 0, 'a prepared transaction inside the barrier ends the cut');
	like($e, qr/in_doubt_transactions: node 2 holds 1 prepared/, '... with in_doubt_transactions naming the node');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.snap}), '0', 'nothing was copied');
	for my $n (@nodes) { is(barrier_active($n), 'false', 'the barrier is down on ' . $n->name . ' after the refusal'); }
	$n2->safe_psql('postgres', q{ROLLBACK PREPARED 'cc_manual'});
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.copy_table_cut('public.src', 'public.snap', 1)}), '3', 'with the prepared transaction gone the copy works');
	$n1->safe_psql('postgres', q{TRUNCATE public.snap});
}

# ---------------------------------------------------------------------------
# D. a second caller of the barrier invalidates the first cut: it is repeated, or ends with barrier_contended
# ---------------------------------------------------------------------------
{
	my $tmp = $PostgreSQL::Test::Utils::tmp_check;
	my $g = "$tmp/gate_cc2";
	append_to_file($g, 'x');
	# The cut waits at "cut_snapshots_taken" with the snapshots taken and the barriers up; another caller raises a new generation on node 3; the cut then lowers its
	# barriers and finds that the barrier of node 3 is not the one it raised.  One attempt: barrier_contended.
	my $c = start_psql($n1, "SET kingres_shard.fault_injection = 'cut_snapshots_taken:wait:$g'; SELECT * FROM kingres.copy_table_cut('public.src', 'public.snap', 1)");
	ok(wait_for_fault_file("$g.reached", 60), 'the cut has taken its snapshots and waits');
	$n3->safe_psql('postgres', q{SELECT kingres.internal_restore_barrier('on', 60000)});
	unlink $g;
	my ($o, $e) = finish_psql($c);
	like($e, qr/barrier_contended/, 'the cut whose barrier was replaced is dropped (one attempt: barrier_contended)');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.snap}), '0', 'and nothing of it is in the target');
	$n3->safe_psql('postgres', q{SELECT kingres.internal_restore_barrier('off')});
	for my $n (@nodes) { is(barrier_active($n), 'false', 'the barrier is down on ' . $n->name); }
	# with three attempts the second one succeeds: the other caller is gone
	append_to_file($g, 'x');
	unlink "$g.reached";
	my $c2 = start_psql($n1, "SET kingres_shard.fault_injection = 'cut_snapshots_taken:wait:$g'; SELECT count(*) FROM kingres.copy_table_cut('public.src', 'public.snap', 3)");
	ok(wait_for_fault_file("$g.reached", 60), 'the cut waits again');
	$n3->safe_psql('postgres', q{SELECT kingres.internal_restore_barrier('on', 60000)});
	$n3->safe_psql('postgres', q{SELECT kingres.internal_restore_barrier('off')});
	unlink $g;
	($o, $e) = finish_psql($c2);
	like($o, qr/3\n$/, 'with attempts left the cut is repeated and succeeds') or diag $e;
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.snap}), '302', 'and the target holds each row once');
	$n1->safe_psql('postgres', q{TRUNCATE public.snap});
}

# ---------------------------------------------------------------------------
# F. the snapshot table as the control plane makes it: its own schema, closed to PUBLIC, a comment, colocated, copied, dropped; and a reference snapshot
# ---------------------------------------------------------------------------
{
	$n1->safe_psql('postgres', q{
		CREATE SCHEMA IF NOT EXISTS kingres_snapshot;
		REVOKE ALL ON SCHEMA kingres_snapshot FROM PUBLIC;
		CREATE TABLE kingres_snapshot.t1_ab (LIKE public.src EXCLUDING ALL);
		REVOKE ALL ON TABLE kingres_snapshot.t1_ab FROM PUBLIC;
		COMMENT ON TABLE kingres_snapshot.t1_ab IS '{"kingresTableSnapshot": 1}';
		SELECT kingres.create_distributed_table('kingres_snapshot.t1_ab'::regclass, 'id'::name, 'public.src'::regclass);
	});
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table d JOIN kingres.dist_table s ON s.colocation_id = d.colocation_id WHERE d.relid = 'kingres_snapshot.t1_ab'::regclass AND s.relid = 'public.src'::regclass}),
		'1', 'the snapshot table is in the colocation group of its source (read on another node)');
	$n1->safe_psql('postgres', q{TRUNCATE TABLE kingres_snapshot.t1_ab});
	my ($rc, $o, $e) = run_sql($n1, q{SELECT coalesce(sum(rows_copied), 0) FROM kingres.copy_table_cut('public.src'::regclass, 'kingres_snapshot.t1_ab'::regclass, 3)});
	is($o, '302', 'the cut copies into a table of its own schema') or diag $e;
	is($n3->safe_psql('postgres', q{SELECT count(*) FROM kingres_snapshot.t1_ab}), '302', 'and every node reads its rows');
	like($n1->safe_psql('postgres', q{SELECT obj_description('kingres_snapshot.t1_ab'::regclass, 'pg_class')}), qr/kingresTableSnapshot/, 'the comment of the table is kept');
	$n1->safe_psql('postgres', q{DROP TABLE kingres_snapshot.t1_ab});
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table WHERE relid::text LIKE 'kingres_snapshot.%'}), '0', 'the drop removes it from the catalog');
	is($n3->safe_psql('postgres', q{SELECT count(*) FROM pg_class WHERE relnamespace = 'kingres_snapshot'::regnamespace}), '0', 'and from every node');

	# a reference snapshot: a reference table that one statement fills on every node
	$n1->safe_psql('postgres', q{
		CREATE TABLE public.refsrc (id int PRIMARY KEY, v text);
		SELECT kingres.create_reference_table('public.refsrc');
		INSERT INTO public.refsrc SELECT g, 'r' FROM generate_series(1, 25) g;
		CREATE TABLE kingres_snapshot.t2_ab (LIKE public.refsrc EXCLUDING ALL);
		REVOKE ALL ON TABLE kingres_snapshot.t2_ab FROM PUBLIC;
		SELECT kingres.create_reference_table('kingres_snapshot.t2_ab'::regclass);
		INSERT INTO kingres_snapshot.t2_ab SELECT * FROM public.refsrc;
	});
	for my $n (@nodes)
	{
		is($n->safe_psql('postgres', q{SET kingres_shard.enable_routing = off; SELECT count(*) FROM kingres_snapshot.t2_ab}), '25', 'the reference snapshot is on ' . $n->name);
	}
	$n1->safe_psql('postgres', q{DROP TABLE kingres_snapshot.t2_ab});
}

# ---------------------------------------------------------------------------
# E. a failure leaves nothing behind; the versions
# ---------------------------------------------------------------------------
{
	$n3->stop;
	my ($rc, $o, $e) = run_sql($n1, q{SELECT * FROM kingres.copy_table_cut('public.src', 'public.snap', 1)});
	isnt($rc, 0, 'a node that cannot be reached ends the copy');
	is(barrier_active($n1), 'false', 'no barrier is left on node 1');
	is(barrier_active($n2), 'false', 'nor on node 2');
	($rc, $o, $e) = run_sql($n1, q{SELECT node_id || ':' || group_id || ':' || coalesce(version, 'NULL') FROM kingres.node_extension_versions() ORDER BY node_id});
	my $ver = $n1->safe_psql('postgres', q{SELECT extversion FROM pg_extension WHERE extname = 'kingres_shard'});
	is($o, "1:0:$ver\n2:1:$ver\n3:2:NULL", 'the versions of the nodes are named, and a node that is down is NULL') or diag $e;
	$n3->start;
}

done_testing();
