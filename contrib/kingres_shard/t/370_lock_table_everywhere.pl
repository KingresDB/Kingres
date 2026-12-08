# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# t/370_lock_table_everywhere.pl
#
# kingres.lock_table_everywhere() (kingres_shard 0.11, phase 23, design/clone-snapshot-phase23.md 15.3, test T31) on a cluster of three nodes:
#   * it takes ACCESS EXCLUSIVE on a distributed table (its parent and the bucket partitions of every node) and on a reference table on every node,
#     inside the caller's transaction, and the locks end with it;
#   * a reader and a writer wait before the call and after it (here: a reader on another node times out while the lock is held);
#   * a node that is busy ends the call with lock_busy, names the node and the holder, and the locks taken on the other nodes are released;
#   * a lost remote session after the lock aborts the transaction (the lock is never lost silently);
#   * a role that may only read the table is refused; outside a transaction block and on a standby the call is refused;
#   * a table that is neither distributed nor a reference table is locked on this node only.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster make_standby run_sql);

my ($n1, $n2, $n3) = make_cluster('lk', 3, replication => 1);
my @nodes = ($n1, $n2, $n3);

$_->safe_psql('postgres', q{CREATE ROLE lk_reader LOGIN; CREATE ROLE lk_writer LOGIN}) for @nodes;
$n1->safe_psql('postgres', q{
	CREATE TABLE public.d (id int PRIMARY KEY, v int);
	SELECT kingres.create_distributed_table('public.d', 'id');
	INSERT INTO public.d SELECT g, g FROM generate_series(1, 200) g;
	CREATE TABLE public.r (id int PRIMARY KEY, v int);
	SELECT kingres.create_reference_table('public.r');
	INSERT INTO public.r SELECT g, g FROM generate_series(1, 20) g;
	CREATE TABLE public.o (id int PRIMARY KEY);
});
# GRANT on a reference table is not propagated yet: the grants are made on every node by hand
$_->safe_psql('postgres', q{
	SET kingres_shard.enable_routing = off;
	GRANT SELECT ON public.r TO lk_reader;
	GRANT SELECT, UPDATE, DELETE ON public.r TO lk_writer;
	GRANT EXECUTE ON FUNCTION kingres.lock_table_everywhere(regclass, int) TO lk_reader, lk_writer;
}) for @nodes;

# The number of ACCESS EXCLUSIVE locks that other sessions hold on a table of schema public and on its bucket partitions on a node.  It reads pg_class
# and pg_locks and never names the table by oid or regclass: that would wait for the very lock that is being looked for.
sub held
{
	my ($node, $table) = @_;
	(my $base = $table) =~ s/^public\.//;
	return $node->safe_psql('postgres', qq{
		SELECT count(*) FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
		 WHERE l.locktype = 'relation' AND l.granted AND l.mode = 'AccessExclusiveLock'
		   AND l.pid <> pg_backend_pid()
		   AND c.relnamespace = 'public'::regnamespace AND c.relname ~ '^$base(_b[0-9]+.*)?\$'});
}

# ---------------------------------------------------------------------------
# The lock on every node, held to the end of the transaction
# ---------------------------------------------------------------------------
my $s1 = $n1->background_psql('postgres', on_error_stop => 0);
$s1->query_safe(q{BEGIN});
$s1->query_safe(q{SELECT kingres.lock_table_everywhere('public.d')});
for my $n (@nodes)
{
	cmp_ok(held($n, 'public.d'), '>=', 1, 'the distributed table is locked ACCESS EXCLUSIVE on ' . $n->name);
}
# a reader on another node waits behind the lock, here for the lock_timeout
{
	my ($rc, $out, $err) = run_sql($n2, q{SET lock_timeout = '700ms'; SELECT count(*) FROM public.d});
	isnt($rc, 0, 'a reader of another node waits behind the lock (and times out here)');
	like($err, qr/lock timeout|canceling statement/, '... with the lock timeout');
	($rc, $out, $err) = run_sql($n3, q{SET lock_timeout = '700ms'; INSERT INTO public.d VALUES (100001, 1)});
	isnt($rc, 0, 'a writer waits as well');
}
$s1->query_safe(q{COMMIT});
for my $n (@nodes)
{
	is(held($n, 'public.d'), '0', 'the lock ended with the transaction on ' . $n->name);
}
is($n2->safe_psql('postgres', q{SELECT count(*) FROM public.d}), '200', 'a reader goes on after the commit, and nothing was written');

# a reference table, and a second call in the same transaction
$s1->query_safe(q{BEGIN});
$s1->query_safe(q{SELECT kingres.lock_table_everywhere('public.r')});
$s1->query_safe(q{SELECT kingres.lock_table_everywhere('public.r')});
for my $n ($n2, $n3)
{
	is(held($n, 'public.r'), '1', 'the reference table is locked on ' . $n->name);
}
$s1->query_safe(q{ROLLBACK});
is(held($n3, 'public.r'), '0', 'and the rollback ends it');

# ---------------------------------------------------------------------------
# A lock followed by the work of the going back (a distributed write and a read in the same transaction) uses the sessions that hold the lock
# ---------------------------------------------------------------------------
$s1->query_safe(q{BEGIN});
$s1->query_safe(q{SELECT kingres.lock_table_everywhere('public.d')});
is($s1->query_safe(q{SELECT count(*) FROM public.d}), '200', 'a distributed read in the same transaction sees the rows');
$s1->query_safe(q{DELETE FROM public.d WHERE id <= 10});
is($s1->query_safe(q{SELECT count(*) FROM public.d}), '190', 'a distributed write in the same transaction works');
$s1->query_safe(q{ROLLBACK});
is($n3->safe_psql('postgres', q{SELECT count(*) FROM public.d}), '200', 'and the rollback undoes it');

# ---------------------------------------------------------------------------
# A node that is busy: the call ends with lock_busy and the other nodes are released
# ---------------------------------------------------------------------------
my $holder = $n3->background_psql('postgres', on_error_stop => 0);
$holder->query_safe(q{BEGIN});
$holder->query_safe(q{LOCK TABLE public.d IN ROW EXCLUSIVE MODE});
my $hpid = $holder->query_safe(q{SELECT pg_backend_pid()});
{
	my ($rc, $out, $err) = run_sql($n1, q{BEGIN; SELECT kingres.lock_table_everywhere('public.d', 300); COMMIT});
	isnt($rc, 0, 'a busy node ends the call');
	like($err, qr/lock_busy: could not lock table public\.d on node 3 within 300 ms, held by pid \Q$hpid\E/, '... naming the node, the wait and the holder');
}
is(held($n1, 'public.d'), '0', 'nothing is held on node 1 after the failure');
is(held($n2, 'public.d'), '0', 'nothing is held on node 2 after the failure');
# the holder is not disturbed, and a call after it ends works
$holder->query_safe(q{COMMIT});
$holder->quit;
{
	my ($rc, $out, $err) = run_sql($n1, q{BEGIN; SELECT kingres.lock_table_everywhere('public.d', 300); COMMIT});
	is($rc, 0, 'after the holder ends the call works') or diag $err;
}

# a holder on this node is met before any other node is touched
my $holder1 = $n1->background_psql('postgres', on_error_stop => 0);
$holder1->query_safe(q{BEGIN});
$holder1->query_safe(q{LOCK TABLE public.r IN ACCESS SHARE MODE});
{
	my ($rc, $out, $err) = run_sql($n1, q{BEGIN; SELECT kingres.lock_table_everywhere('public.r', 100); COMMIT});
	isnt($rc, 0, 'a reader of the table on this node keeps the call out');
	like($err, qr/lock_busy: could not lock table public\.r on node 1 within 100 ms/, '... on node 1');
}
$holder1->query_safe(q{ROLLBACK});
$holder1->quit;

# ---------------------------------------------------------------------------
# A lost session after the lock aborts the transaction: the local row written after the lock is not committed
# ---------------------------------------------------------------------------
$s1->query_safe(q{BEGIN});
$s1->query_safe(q{SELECT kingres.lock_table_everywhere('public.d')});
$s1->query_safe(q{INSERT INTO public.o VALUES (1)});
my $victim = $n2->safe_psql('postgres', q{
	SELECT l.pid FROM pg_locks l WHERE l.locktype = 'relation' AND l.granted AND l.mode = 'AccessExclusiveLock'
	   AND l.relation = 'public.d'::regclass AND l.pid <> pg_backend_pid() LIMIT 1});
ok($victim ne '', 'the session of node 2 that holds the lock is found');
$n2->safe_psql('postgres', "SELECT pg_terminate_backend($victim)");
$n2->poll_query_until('postgres', "SELECT count(*) = 0 FROM pg_stat_activity WHERE pid = $victim");
# the next distributed read would open a new session without the lock, if the lost one were forgotten silently
$s1->query(q{SELECT count(*) FROM public.d});
$s1->query(q{COMMIT});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.o}), '0', 'the transaction did not commit: the local row written after the lock is not there');
$s1->query(q{ROLLBACK});
$s1->quit;
$s1 = $n1->background_psql('postgres', on_error_stop => 0);
is(held($n1, 'public.d'), '0', 'and the lock is gone on the origin');
is(held($n3, 'public.d'), '0', 'and on node 3');

# ---------------------------------------------------------------------------
# The refusals
# ---------------------------------------------------------------------------
{
	my ($rc, $out, $err) = run_sql($n1, q{SELECT kingres.lock_table_everywhere('public.d')});
	isnt($rc, 0, 'outside a transaction block the call is refused');
	like($err, qr/must run in a transaction block/, '... and says why');
	($rc, $out, $err) = run_sql($n1, q{BEGIN; SELECT kingres.lock_table_everywhere('public.d', -5); COMMIT});
	like($err, qr/must be between 0 and/, 'a negative wait is refused');
}
{
	my ($rc, $out, $err) = run_sql($n1, q{BEGIN; SELECT kingres.lock_table_everywhere('public.r'); COMMIT}, extra_params => ['-U', 'lk_reader']);
	isnt($rc, 0, 'a role that can only read the table is refused');
	like($err, qr/permission denied for table r/, '... by the privilege of LOCK TABLE');
	is(held($n2, 'public.r'), '0', 'and nothing is held on another node');
	($rc, $out, $err) = run_sql($n1, q{BEGIN; SELECT kingres.lock_table_everywhere('public.r'); COMMIT}, extra_params => ['-U', 'lk_writer']);
	is($rc, 0, 'a role that may update the table can lock it on every node') or diag $err;
}
{
	# a remote node refuses a role that cannot lock the table there (the privilege is checked on every node)
	$n3->safe_psql('postgres', q{SET kingres_shard.enable_routing = off; REVOKE ALL ON public.r FROM lk_writer});
	my ($rc, $out, $err) = run_sql($n1, q{BEGIN; SELECT kingres.lock_table_everywhere('public.r'); COMMIT}, extra_params => ['-U', 'lk_writer']);
	isnt($rc, 0, 'a role that may not lock the table on one node is refused');
	like($err, qr/permission denied for table r/, '... by that node');
	is(held($n1, 'public.r'), '0', 'and the lock of the first node is gone');
	$n3->safe_psql('postgres', q{SET kingres_shard.enable_routing = off; GRANT SELECT, UPDATE, DELETE ON public.r TO lk_writer});
}

# a table that is neither distributed nor a reference table is locked here only
$s1->query_safe(q{BEGIN});
$s1->query_safe(q{SELECT kingres.lock_table_everywhere('public.o')});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE relation = 'public.o'::regclass AND mode = 'AccessExclusiveLock' AND pid <> pg_backend_pid()}), '1', 'an ordinary table is locked on this node');
is($n2->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE locktype = 'relation' AND mode = 'AccessExclusiveLock' AND pid <> pg_backend_pid()}), '0', '... and nowhere else');
$s1->query_safe(q{ROLLBACK});
$s1->quit;

# on a standby
{
	my $sb = make_standby($n1, 'lk_sb');
	$n1->wait_for_catchup($sb);
	my ($rc, $out, $err) = run_sql($sb, q{BEGIN; SELECT kingres.lock_table_everywhere('public.d'); COMMIT});
	isnt($rc, 0, 'on a standby the call is refused');
	like($err, qr/in recovery|read-only/, '... because the server is in recovery');
	$sb->stop;
}

done_testing();
