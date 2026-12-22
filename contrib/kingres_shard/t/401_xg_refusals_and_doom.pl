# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/401_xg_refusals_and_doom.pl: kingres_shard.serializable_across_groups = enforce (issue 99, ADR 0085): what the mode refuses and what it ends
# (tests T1.6, T1.14 to T1.16, T1.18, T1.19, T1.21 of the test plan; spikes S3 and S5): two-phase commit of a cross-group transaction, READ ONLY and
# DEFERRABLE, two roles on one node, the role kingres_cross_group, savepoints, the latch of the mode, the wait bound and the idle bound.
# Three nodes, group g on node g + 1; the sessions are on node 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql wait_waiter);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgr', 'enforce', extra => "kingres_shard.xg_gate_timeout = 1500\nkingres_shard.xg_idle_timeout = 3000\n");
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
sub rd { my ($g, $i) = @_; return "SELECT val FROM public.kv WHERE id = $k->{$g}[$i // 0];" }
sub epochs { return join('/', map { $_->safe_psql('postgres', 'SELECT epoch FROM kingres.xg_gate') } ($n1, $n2, $n3)); }
sub gates { return $n1->safe_psql('postgres', 'SELECT gates_taken FROM kingres.xg_status()'); }

# --- a single-group transaction takes no gate and writes nothing ------------------------------------------------------------------------
{
	my $g0 = gates();
	my ($rc, undef, $err) = run_sql($n1, "$SER " . rd(1) . " UPDATE public.kv SET val = val WHERE id = $k->{1}[0]; " . rd(1, 1) . ' COMMIT;');
	is($rc, 0, 'one remote group: commits');
	is(gates(), $g0, 'one group: no gate was taken');
	($rc, undef, $err) = run_sql($n1, "$SER " . rd(0) . ' COMMIT;');
	is(gates(), $g0, 'the local group alone: no gate');
	is(epochs(), '0/0/0', 'no epoch changed');
}

# --- a cross-group transaction commits with two-phase commit and counts in the epoch of every group it worked on ------------------------
{
	my ($rc, undef, $err) = run_sql($n1, "$SER $HINT " . rd(0) . ' ' . rd(1) . ' ' . rd(2) . ' COMMIT;');
	is($rc, 0, 'hint, three groups: commits') or diag($err);
	is(epochs(), '1/1/1', 'the epoch of each of the three groups moved by one');
	is($n2->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '0', 'nothing stays prepared');
	my $log = $n2->logfile;
	my $text = PostgreSQL::Test::Utils::slurp_file($log);
	like($text, qr/PREPARE TRANSACTION 'kingres_h0_/, 'the remote branch of a read-only cross-group transaction was prepared (always two-phase)');
	($rc, undef, $err) = run_sql($n1, "$SER " . rd(1) . ' ' . rd(2) . ' COMMIT;');
	is($rc, 0, 'no hint, two remote groups, nothing else going on: commits') or diag($err);
	is(epochs(), '1/2/2', 'groups 1 and 2 moved, group 0 did not');
	($rc, undef, $err) = run_sql($n1, "$SER " . rd(1) . ' ' . rd(2) . ' ROLLBACK;');
	is(epochs(), '1/2/2', 'a rolled back cross-group transaction leaves no epoch change');
}

# --- READ ONLY and DEFERRABLE (T1.14) ---------------------------------------------------------------------------------------------------
{
	for my $mode ('READ ONLY', 'READ ONLY DEFERRABLE')
	{
		my ($rc, undef, $err) = run_sql($n1, "\\set VERBOSITY verbose\nBEGIN ISOLATION LEVEL SERIALIZABLE $mode; " . rd(1) . ' ' . rd(2) . ' COMMIT;');
		like($err, qr/ERROR:  0A000: a READ ONLY or DEFERRABLE SERIALIZABLE transaction cannot work on more than one shard group in enforce mode/, "$mode, two groups: 0A000");
		($rc, undef, $err) = run_sql($n1, "BEGIN ISOLATION LEVEL SERIALIZABLE $mode; " . rd(1) . ' COMMIT;');
		is($rc, 0, "$mode, one group: fine");
	}
	my ($rc, undef, $err) = run_sql($n1, "\\set VERBOSITY verbose\n$SER SET TRANSACTION READ ONLY; $HINT ROLLBACK;");
	like($err, qr/0A000/, 'the hint in a READ ONLY transaction is refused');
}

# --- two roles on one node (T1.15, S5) ----------------------------------------------------------------------------------------------------
{
	$_->safe_psql('postgres', 'GRANT kingres_cross_group TO app; GRANT USAGE ON SCHEMA public TO app') for ($n1, $n2, $n3);
	my ($rc, undef, $err) = run_sql($n1, "\\set VERBOSITY verbose\n$SER " . rd(1) . ' SET ROLE app; ' . rd(1, 1) . ' ROLLBACK;');
	like($err, qr/ERROR:  0A000: a cross-group SERIALIZABLE transaction cannot use two roles on one node/, 'SET ROLE after a branch to node 2 exists, then a statement that needs node 2: 0A000');
	($rc, undef, $err) = run_sql($n1, "$SER SET ROLE app; " . rd(1) . ' ' . rd(2) . ' COMMIT;');
	is($rc, 0, 'a role chosen before any node was reached: fine') or diag($err);
	($rc, undef, $err) = run_sql($n1, "$SER SET LOCAL ROLE app; " . rd(1) . ' RESET ROLE; ' . rd(2) . ' COMMIT;');
	is($rc, 0, 'one role per node, two nodes, the roles differ across nodes: fine');
}

# --- the role kingres_cross_group (T1.21) ------------------------------------------------------------------------------------------------
{
	$_->safe_psql('postgres', 'REVOKE kingres_cross_group FROM app') for ($n1, $n2, $n3);
	my ($rc, undef, $err) = run_sql($n1, "\\set VERBOSITY verbose\nSET ROLE app; $SER $HINT " . rd(1) . ' ROLLBACK;');
	like($err, qr/ERROR:  42501: permission denied: a cross-group SERIALIZABLE transaction needs the role kingres_cross_group/, 'the hint without the role: 42501 at the local gate');
	($rc, undef, $err) = run_sql($n1, "\\set VERBOSITY verbose\nSET ROLE app; $SER " . rd(1) . ' ' . rd(2) . ' ROLLBACK;');
	like($err, qr/ERROR:  42501: permission denied: a cross-group SERIALIZABLE transaction needs the role kingres_cross_group on group \d/, 'two remote groups without the role: 42501 from the node');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; $SER " . rd(1) . ' COMMIT;');
	is($rc, 0, 'one group without the role: fine');
	$_->safe_psql('postgres', 'GRANT kingres_cross_group TO app') for ($n1, $n2, $n3);
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; $SER $HINT " . rd(0) . ' ' . rd(1) . ' COMMIT;');
	is($rc, 0, 'with the role: fine') or diag($err);
	$_->safe_psql('postgres', 'REVOKE kingres_cross_group FROM app') for ($n1, $n2, $n3);
}

# --- savepoints (T1.6, T1.18, S3) --------------------------------------------------------------------------------------------------------
{
	# the second group reached inside a savepoint that is rolled back: the next statement fails with 40001
	my $s = sess($n1);
	my ($o, $e) = xqs($s, "$SER " . rd(1) . ' SAVEPOINT a;' . rd(2));
	is($e, '', 'savepoints: the second group is reached inside a savepoint');
	($o, $e) = xqs($s, 'ROLLBACK TO SAVEPOINT a;');
	is($e, '', 'savepoints: rolled back');
	($o, $e) = xqs($s, rd(1, 1));
	like($e, qr/could not serialize access: a cross-group gate was lost with a rolled back savepoint/, 'savepoints: the next statement fails with 40001 (doomed)');
	($o, $e) = xqs($s, 'COMMIT;');
	is($o, 'ROLLBACK', 'savepoints: a doomed transaction ends in a rollback') if $o ne '';
	$s->quit;
	# released savepoint: fine
	$s = sess($n1);
	($o, $e) = xqs($s, "$SER " . rd(1) . ' SAVEPOINT a;' . rd(2) . ' RELEASE SAVEPOINT a; ' . rd(1, 1) . ' COMMIT;');
	is($e, '', 'savepoints: reached inside a savepoint that is released: fine');
	# reached at level 1: fine, and a later savepoint that rolls back does not matter
	($o, $e) = xqs($s, "$SER " . rd(1) . ' ' . rd(2) . ' SAVEPOINT a; ' . rd(1, 1) . ' ROLLBACK TO SAVEPOINT a; ' . rd(2, 1) . ' COMMIT;');
	is($e, '', 'savepoints: reached at level 1, a savepoint after it rolled back: fine');
	$s->quit;
	# a failed gate caught in a savepoint: the next statement fails again (T1.18)
	my ($a, $b) = (sess($n1), sess($n1));
	xqs($a, "$SER " . rd(1) . ' ' . rd(2));
	($o, $e) = xqs($b, "$SER " . rd(1) . ' SAVEPOINT s; ' . rd(2));
	like($e, qr/the cross-group gate of group \d is busy/, 'a failed late gate: 40001');
	($o, $e) = xqs($b, 'ROLLBACK TO SAVEPOINT s; ' . rd(1, 1));
	like($e, qr/could not serialize access/, 'the failure caught in a savepoint: the next statement fails again');
	xqs($b, 'ROLLBACK;'); xqs($a, 'ROLLBACK;');
	$a->quit; $b->quit;
}

# --- the latch of the mode (T1.16) --------------------------------------------------------------------------------------------------------
{
	my ($rc, undef, $err) = run_sql($n1, "$SER " . rd(1) . " SET LOCAL kingres_shard.serializable_across_groups = 'warn'; " . rd(2) . ' COMMIT;');
	is($rc, 0, 'latch: SET LOCAL to warn after the first group: commits') or diag($err);
	unlike($err, qr/WARNING/, 'latch: no warning: the transaction stays enforce');
	my $before = epochs();
	($rc, undef, $err) = run_sql($n1, "$SER " . rd(1) . " SET LOCAL kingres_shard.serializable_across_groups = 'warn'; " . rd(2) . ' COMMIT;');
	isnt(epochs(), $before, 'latch: the second group was gated (the epochs moved)');
	$n1->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = 'warn'");
	($rc, undef, $err) = run_sql($n1, "$SER " . rd(1) . " SET LOCAL kingres_shard.serializable_across_groups = 'enforce'; " . rd(2) . ' COMMIT;');
	like($err, qr/reached a second shard group/, 'latch: a transaction latched as warn stays warn');
	$n1->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = 'enforce'");
}

# --- the wait bound and the idle bound (T1.19) ------------------------------------------------------------------------------------------
{
	my $holder = sess($n2);
	xqs($holder, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE;");
	my $s = sess($n1);
	my $t0 = time;
	my ($o, $e) = xqs($s, "$SER $HINT " . rd(0) . ' ' . rd(1));
	my $dt = time - $t0;
	like($e, qr/could not serialize access: waited 1500 ms for the cross-group gate of group 1/, 'timeout: a fresh gate wait ends with 40001, not 55P03');
	cmp_ok($dt, '<', 6, 'timeout: after about xg_gate_timeout, not node_timeout');
	xqs($s, 'ROLLBACK;');
	($o, $e) = xqs($s, rd(1));
	is($e, '', 'timeout: the session is usable afterwards');
	xqs($holder, 'ROLLBACK;'); $holder->quit;
	($o, $e) = xqs($s, "$SER $HINT " . rd(0) . ' ' . rd(1) . ' COMMIT;');
	is($e, '', 'timeout: with the holder gone the same transaction commits');
	$s->quit;
	# idle: a cross-group transaction that sits idle holds the gates and is ended
	my $idle = sess($n1);
	xqs($idle, "$SER $HINT " . rd(1) . ' ' . rd(2));
	sleep 5;
	my $other = sess($n1);
	($o, $e) = xqs($other, "$SER $HINT " . rd(1) . ' COMMIT;');
	is($e, '', 'idle: after xg_idle_timeout the gates of the idle transaction are free again') or diag($e);
	$other->quit;
	eval { $idle->quit; };
}

done_testing();
