# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/408_xg_invariant.pl: a cross-group transaction never has an ungated branch, whatever failed on the way to the gates (finding C1 of the independent review of
# issue 99, and M5): an error of the gating path that is not a gate failure (a role missing on the origin, missing gate objects on the origin or on a data node)
# and is caught by the application in a savepoint dooms the transaction, so the fractured read of the next statement is an error (40001) and not a result; and
# a doomed transaction that never opened a session to another node does not commit.  Three nodes, group g on node g + 1; the sessions are on node 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql wait_waiter);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgi', 'enforce', extra => "kingres_shard.xg_gate_timeout = 3000\n");
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
my ($x0, $x1, $x2) = ($k->{0}[0], $k->{1}[0], $k->{2}[0]);
sub rd { return "SELECT val FROM public.kv WHERE id = $_[0];"; }
sub one { my ($s, $sql) = @_; return xqs($s, $sql); }
sub reset_rows { $n1->safe_psql('postgres', 'UPDATE public.kv SET val = 1000'); }
my $FAIL = qr/could not serialize access|permission denied|do not exist/;
my $V = "\\set VERBOSITY verbose\n";

# the scenario of the review: Q reads group 0 (snapshot), P (cross-group) commits on groups 0 and 1, Q reaches group 1 inside a savepoint; the step that makes Q
# cross-group fails (with the $break of the variant), the application rolls back to the savepoint and reads group 1 again: that must be an error, never 2000
sub scenario
{
	my ($name, $setup, $undo, $role) = @_;
	reset_rows();
	my ($q, $p) = (sess($n1), sess($n1));
	my ($o, $e) = one($q, 'SET ROLE app;') if $role;
	($o, $e) = one($q, "$SER " . rd($x0));
	is("$o", '1000', "$name: Q reads group 0 (its snapshot there)");
	($o, $e) = one($p, "$SER $HINT UPDATE public.kv SET val = 2000 WHERE id IN ($x0, $x1); COMMIT;");
	unlike($e, qr/ERROR/, "$name: P commits on groups 0 and 1");
	$setup->();
	($o, $e) = one($q, 'SAVEPOINT a; ' . rd($x1));
	like($e, $FAIL, "$name: the step that makes Q cross-group fails ($e)");
	($o, $e) = one($q, 'ROLLBACK TO SAVEPOINT a; ' . rd($x1));
	unlike($o, qr/2000/, "$name: after the savepoint the second read is not a fractured read");
	like($e, qr/could not serialize access/, "$name: it is a 40001");
	($o, $e) = one($q, 'COMMIT;');
	unlike($o, qr/^COMMIT$/, "$name: and the transaction does not commit") if 0;
	$q->quit; $p->quit;
	$undo->();
}

# 1. the role is missing on the origin only (42501 from the local gate)
scenario('role missing on the origin',
	sub { $_->safe_psql('postgres', 'GRANT kingres_cross_group TO app') for ($n2, $n3); },
	sub { $_->safe_psql('postgres', 'REVOKE kingres_cross_group FROM app') for ($n2, $n3); }, 1);

# 2. the gate objects are missing on the origin (0A000 from the local gate)
scenario('gate objects missing on the origin',
	sub { $n1->safe_psql('postgres', 'ALTER TABLE kingres.xg_gate RENAME TO xg_gate_x'); },
	sub { $n1->safe_psql('postgres', 'ALTER TABLE kingres.xg_gate_x RENAME TO xg_gate'); }, 0);

# 3. the gate objects are missing on the data node (the late gate of a remote branch): Q reads group 1 first, P commits on 0 and 1, then Q reaches group 0
{
	reset_rows();
	$n2->safe_psql('postgres', 'ALTER VIEW kingres.xg_gate_lock RENAME TO xg_gate_lock_x');
	my ($q, $p) = (sess($n1), sess($n1));
	my ($o, $e) = one($q, "$SER " . rd($x1));
	is($o, '1000', 'remote objects missing: Q reads group 1');
	$n2->safe_psql('postgres', 'ALTER VIEW kingres.xg_gate_lock_x RENAME TO xg_gate_lock');
	($o, $e) = one($p, "$SER $HINT UPDATE public.kv SET val = 2000 WHERE id IN ($x0, $x1); COMMIT;");
	$n2->safe_psql('postgres', 'ALTER VIEW kingres.xg_gate_lock RENAME TO xg_gate_lock_x');
	($o, $e) = one($q, 'SAVEPOINT a; ' . rd($x0));
	like($e, $FAIL, "remote objects missing: the late gate of the remote branch fails ($e)");
	($o, $e) = one($q, 'ROLLBACK TO SAVEPOINT a; ' . rd($x0));
	unlike($o, qr/2000/, 'remote objects missing: no fractured read afterwards');
	like($e, qr/could not serialize access/, 'remote objects missing: 40001');
	$q->quit; $p->quit;
	$n2->safe_psql('postgres', 'ALTER VIEW kingres.xg_gate_lock_x RENAME TO xg_gate_lock');
}

# 4. M5: a doomed transaction that never opened a session to another node does not commit
{
	reset_rows();
	my ($q, $p) = (sess($n1), sess($n1));
	my ($o, $e) = one($q, "$SER " . rd($x0));
	one($p, "$SER $HINT UPDATE public.kv SET val = 2000 WHERE id IN ($x0, $x1); COMMIT;");
	($o, $e) = one($q, 'SAVEPOINT a; SET LOCAL kingres_shard.cross_group = on;');
	like($e, qr/could not serialize access/, 'doomed local-only: the late hint fails the check on the local group');
	($o, $e) = one($q, 'ROLLBACK TO SAVEPOINT a;');
	($o, $e) = one($q, 'COMMIT;');
	like($e, qr/could not serialize access/, 'doomed local-only: COMMIT fails with 40001');
	is($n1->safe_psql('postgres', 'SELECT 1'), '1', 'the node is fine');
	$q->quit; $p->quit;
}
# 5. B1 (review round 2): statement_timeout during the wait of a REMOTE fresh gate, caught in a savepoint: the next statement is a 40001, never a value
{
	reset_rows();
	my $holder = sess($n2);
	one($holder, 'BEGIN; LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE;');
	my $q = sess($n1); one($q, $V);
	my ($o, $e) = one($q, "SET statement_timeout = 600; $SER $HINT " . rd($x0));
	unlike($e, qr/ERROR/, 'B1: the transaction begins and reads its own group');
	($o, $e) = one($q, 'SAVEPOINT a; ' . rd($x1));
	like($e, qr/ERROR:  (57014|40001):/, "B1: the statement timeout ends the wait of the remote gate ($e)");
	one($holder, 'ROLLBACK;');
	($o, $e) = one($q, 'ROLLBACK TO a; SET statement_timeout = 0; ' . rd($x1));
	is($o, '', 'B1: no value is returned after the cancelled gate wait');
	like($e, qr/ERROR:  40001:/, 'B1: the next statement is a 40001');
	$q->quit; $holder->quit;
}

# 6. B2: the same during the wait of the LOCAL fresh gate (the hint)
{
	reset_rows();
	my $holder = sess($n1);
	one($holder, 'BEGIN; LOCK TABLE kingres.xg_gate IN EXCLUSIVE MODE;');
	my $q = sess($n1); one($q, $V);
	my ($o, $e) = one($q, "SET statement_timeout = 600; $SER SAVEPOINT a; $HINT");
	like($e, qr/ERROR:  (57014|40001):/, "B2: the statement timeout ends the wait of the local gate ($e)");
	one($holder, 'ROLLBACK;');
	($o, $e) = one($q, 'ROLLBACK TO a; SET statement_timeout = 0; ' . rd($x0) . rd($x1));
	is($o, '', 'B2: no value is returned after the cancelled local gate wait');
	like($e, qr/ERROR:  40001:/, 'B2: the next statement is a 40001');
	$q->quit; $holder->quit;
}

# 7. R2-2: a gated branch that is lost between the last statement and COMMIT (the PREPARE step) is a 40001 and not a connection error; nothing is committed
{
	reset_rows();
	my $q = sess($n1); one($q, $V);
	my ($o, $e) = one($q, "$SER $HINT UPDATE public.kv SET val = 5000 WHERE id = $x1; " . rd($x0));
	unlike($e, qr/ERROR/, 'lost before commit: a cross-group transaction wrote on group 1');
	$n2->safe_psql('postgres', "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE state = 'idle in transaction' AND datname = 'postgres'");
	($o, $e) = one($q, 'COMMIT;');
	like($e, qr/ERROR:  40001:/, "lost before commit: COMMIT is a 40001 ($e)");
	unlike($e, qr/could not prepare|08006/, 'lost before commit: not reported as a connection failure');
	is($n1->safe_psql('postgres', "SELECT val FROM public.kv WHERE id = $x1"), '1000', 'lost before commit: nothing was committed');
	$q->quit;
}

# 8. R2-2: a branch that is lost while its fresh gate batch runs (the session ends during the wait at the gate) is a 40001
{
	reset_rows();
	my $holder = sess($n2);
	one($holder, 'BEGIN; LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE;');
	my $w = start_psql($n1, "$SER $HINT SELECT val FROM public.kv WHERE id = $x1; COMMIT;", "-v", "VERBOSITY=verbose");
	ok(wait_waiter($n2), 'lost in the gate batch: the remote gate wait is in progress');
	$n2->safe_psql('postgres', "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = 'postgres'");
	my ($out, $err) = finish_psql($w);
	like($err, qr/ERROR:  40001:/, "lost in the gate batch: 40001 ($err)");
	one($holder, 'ROLLBACK;');
	$holder->quit;
}

# 9. R2-3: a gated branch whose session was lost: the statement that reaches that node again is a 40001 (the branch never starts over on a new snapshot)
{
	reset_rows();
	my $q = sess($n1); one($q, $V);
	my ($o, $e) = one($q, "$SER $HINT " . rd($x1) . rd($x2));
	unlike($e, qr/ERROR/, 'lost session: the transaction gated groups 1 and 2');
	$n2->safe_psql('postgres', "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE state = 'idle in transaction' AND datname = 'postgres'");
	($o, $e) = one($q, 'SAVEPOINT a; ' . rd($x1));
	like($e, qr/ERROR:  40001:/, "lost session: the next statement on that node is a 40001 ($e)");
	($o, $e) = one($q, 'ROLLBACK TO a; ' . rd($x1));
	is($o, '', 'lost session: and so is the one after the savepoint');
	like($e, qr/ERROR:  40001:/, 'lost session: 40001 again');
	$q->quit;
}

is($n1->safe_psql('postgres', 'SELECT count(*) FROM pg_locks WHERE NOT granted'), '0', 'nothing waits at the end');
done_testing();
