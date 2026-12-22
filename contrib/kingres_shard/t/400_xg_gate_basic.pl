# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/400_xg_gate_basic.pl: kingres_shard.serializable_across_groups = enforce (issue 99, ADR 0085), the gates (tests T1.1, T1.2, T1.13, T1.19 to T1.21 of the
# test plan, and the spikes S1 and S2 of the design: a fresh gate takes the snapshot after the lock, on the real BEGIN batch of a remote branch and from the
# hint on the local group).  Three nodes, group g on node g + 1; the sessions are on node 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql wait_waiter);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgb', 'enforce');
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';

# --- the objects --------------------------------------------------------------------------------------------------------------------
for my $n ($n1, $n2, $n3)
{
	is($n->safe_psql('postgres', 'SELECT kingres.xg_ready()'), 't', $n->name . ': the gate objects exist');
	is($n->safe_psql('postgres', 'SELECT gate || \'/\' || epoch FROM kingres.xg_gate'), '0/0', $n->name . ': one gate row, epoch 0');
}
is($n1->safe_psql('postgres', 'SHOW kingres_shard.serializable_across_groups'), 'enforce', 'the setting accepts enforce');
{
	my ($rc, undef, $err) = run_sql($n1, "SET ROLE app; SELECT * FROM kingres.xg_gate;");
	like($err, qr/permission denied for table xg_gate/, 'the gate table has no grant');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; BEGIN; LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; ROLLBACK;");
	like($err, qr/permission denied for/, 'a role without kingres_cross_group cannot take the gate lock');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; SELECT kingres.xg_enter();");
	like($err, qr/permission denied for function xg_enter/, 'nor call xg_enter');
	$n1->safe_psql('postgres', 'GRANT kingres_cross_group TO app');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; BEGIN; LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; UPDATE kingres.xg_gate_lock SET gate = 1; ROLLBACK;");
	like($err, qr/cannot update view|not automatically updatable|permission denied/, 'the gate view cannot be updated');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; SELECT kingres.xg_enter();");
	like($err, qr/the gate lock is not held/, 'xg_enter without the gate lock is refused');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; BEGIN ISOLATION LEVEL SERIALIZABLE; LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); SELECT kingres.xg_enter(); ROLLBACK;");
	is($rc, 0, 'with the role: lock, enter, and enter again in one transaction (once per transaction)');
	$n1->safe_psql('postgres', 'REVOKE kingres_cross_group FROM app');
}
is($n1->safe_psql('postgres', 'SELECT epoch FROM kingres.xg_gate'), '0', 'rolled back entries leave no epoch change');

# --- S1: a fresh remote gate takes the snapshot after the lock (the real BEGIN batch) -----------------------------------------------
{
	my $holder = sess($n2);
	my ($o, $e) = xq($holder, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); UPDATE public.kv SET val = 2000 WHERE id = $k->{1}[0];");
	is($e, '', 'S1: the holder holds the gate on group 1 and has an uncommitted change');
	my $a = start_psql($n1, "$SER $HINT SELECT 'seen=' || val FROM public.kv WHERE id = $k->{1}[0]; COMMIT;");
	ok(wait_waiter($n2), 'S1: the session of node 1 waits at the gate of group 1');
	($o, $e) = xq($holder, 'COMMIT;');
	my ($out, $err) = finish_psql($a);
	like($out, qr/seen=2000/, 'S1: the branch took its snapshot after the gate: it sees the change committed while it waited') or diag($err);
	$holder->quit;
	$n1->safe_psql('postgres', "UPDATE public.kv SET val = 1000 WHERE id = $k->{1}[0]");
}

# --- S2: the hint takes the local gate before the snapshot ------------------------------------------------------------------------
{
	my $holder = sess($n1);
	my ($o, $e) = xq($holder, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter(); UPDATE public.kv SET val = 3000 WHERE id = $k->{0}[0];");
	is($e, '', 'S2: a holder of the local gate with an uncommitted change');
	my $a = start_psql($n1, "$SER $HINT SELECT 'seen=' || val FROM public.kv WHERE id = $k->{0}[0]; COMMIT;");
	ok(wait_waiter($n1), 'S2: the hinted transaction waits at the local gate');
	xq($holder, 'COMMIT;');
	my ($out, $err) = finish_psql($a);
	like($out, qr/seen=3000/, 'S2: the local snapshot was taken after the gate') or diag($err);
	$holder->quit;
	$n1->safe_psql('postgres', "UPDATE public.kv SET val = 1000 WHERE id = $k->{0}[0]");
}

# --- issue 54 ------------------------------------------------------------------------------------------------------------------------
my ($w1, $w2) = ($k->{1}[0], $k->{2}[0]);
my $COUNT = "SELECT count(*) FROM public.kv WHERE id IN ($w1, $w2) AND val = 1000;";
# the rule of the application: a wallet is zeroed only while both are 1000 (one statement of a DO block, so that a script can run it)
sub rule { my ($mine) = @_; return "DO \$\$ BEGIN IF (SELECT count(*) FROM public.kv WHERE id IN ($w1, $w2) AND val = 1000) = 2 THEN UPDATE public.kv SET val = 0 WHERE id = $mine; END IF; END \$\$;"; }
sub reset_wallets { $n1->safe_psql('postgres', "UPDATE public.kv SET val = 1000 WHERE id IN ($w1, $w2)"); }
sub zeroed { return $n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id IN ($w1, $w2) AND val = 0"); }
sub setmode { $n1->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = '$_[0]'"); }

# warn (the control): both commit, a write skew; each transaction reads 2 and writes its own wallet
{
	setmode('warn');
	my ($a, $b) = (sess($n1), sess($n1));
	my ($oa) = xqs($a, "$SER $COUNT"); my ($ob) = xqs($b, "$SER $COUNT");
	is("$oa/$ob", '2/2', 'issue 54, warn: both read two wallets with 1000');
	xq($a, "UPDATE public.kv SET val = 0 WHERE id = $w1;"); xq($b, "UPDATE public.kv SET val = 0 WHERE id = $w2;");
	xq($a, 'COMMIT;'); xq($b, 'COMMIT;');
	is(zeroed(), '2', 'issue 54, warn: both commit, both wallets are zero (the write skew, the control)');
	$a->quit; $b->quit; reset_wallets();
	setmode('enforce');
}

# enforce, no hint: the second transaction fails at once, at the gate of the first group it reached
{
	my ($a, $b) = (sess($n1), sess($n1));
	my ($o, $e) = xqs($a, "$SER $COUNT");
	is("$o|$e", '2|', 'issue 54, enforce: the first transaction reads two wallets');
	my $t0 = time;
	($o, $e) = xqs($b, "$SER $COUNT");
	like($e, qr/could not serialize access: the cross-group gate of group \d is busy/, 'issue 54, enforce: the second one fails with 40001 at once, the gate is busy');
	cmp_ok(time - $t0, '<', 4, 'it did not wait for xg_gate_timeout');
	($o, $e) = xqs($b, 'ROLLBACK;');
	($o, $e) = xqs($a, "UPDATE public.kv SET val = 0 WHERE id = $w1; COMMIT;");
	is($e, '', 'the first one commits');
	is(zeroed(), '1', 'exactly one wallet is zero: a serial result');
	($o, $e) = xqs($b, "$SER $COUNT");
	is("$o|$e", '1|', 'the retry reads one wallet with 1000 and so does not write');
	xq($b, 'COMMIT;');
	$a->quit; $b->quit; reset_wallets();
}

# enforce, with the hint: the second transaction waits for the first, and then sees its result
{
	my $a = sess($n1);
	my ($o, $e) = xqs($a, "$SER $HINT $COUNT");
	is("$o|$e", '2|', 'issue 54, hint: the first transaction reads two wallets');
	my $b = start_psql($n1, "$SER $HINT " . rule($w2) . ' COMMIT;');
	ok(wait_waiter($n1), 'issue 54, hint: the second waits at the local gate');
	($o, $e) = xqs($a, "UPDATE public.kv SET val = 0 WHERE id = $w1; COMMIT;");
	is($e, '', 'issue 54, hint: the first commits');
	my ($out, $err) = finish_psql($b);
	is($err, '', 'issue 54, hint: the second commits too') or diag($err);
	is(zeroed(), '1', 'issue 54, hint: exactly one wallet is zero: the second saw the first');
	$a->quit; reset_wallets();
}

# the counters
{
	my $r = $n1->safe_psql('postgres', 'SELECT gates_taken > 0, busy_failures >= 1, ungated_begins FROM kingres.xg_status()');
	is($r, 't|t|0', 'xg_status shows the counters');
}

done_testing();
