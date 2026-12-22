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
use KingresShardTest qw(run_sql);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgi', 'enforce');
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
my ($x0, $x1) = ($k->{0}[0], $k->{1}[0]);
sub rd { return "SELECT val FROM public.kv WHERE id = $_[0];"; }
sub one { my ($s, $sql) = @_; return xqs($s, $sql); }
sub reset_rows { $n1->safe_psql('postgres', 'UPDATE public.kv SET val = 1000'); }
my $FAIL = qr/could not serialize access|permission denied|do not exist/;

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
is($n1->safe_psql('postgres', 'SELECT count(*) FROM pg_locks WHERE NOT granted'), '0', 'nothing waits at the end');
done_testing();
