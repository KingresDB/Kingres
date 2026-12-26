# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/411_xg_cancel.pl: round 2 of the review of issue 99 (ADR 0085): a gate wait that is cancelled (pg_cancel_backend) or ended by statement_timeout, caught in a savepoint,
# dooms the transaction (the next read is 40001, never a fractured value); a remote branch that is ended by the idle bound of its own node reaches the client as
# 40001; the origin's own idle bound ends the session with 25P03; no read of a user statement is ever sent to a standby (T1.22).  Three nodes, group g on node g + 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql make_standby register_standby wait_catchup);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgc', 'enforce', replication => 1);
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
my ($x0, $x1, $x2) = map { $k->{$_}[0] } (0, 1, 2);
sub rd { return "SELECT val FROM public.kv WHERE id = $_[0];"; }
sub one { my ($s, $sql) = @_; return xqs($s, $sql); }

# a holder of the gate of group 1 that stays open
sub holder
{
	my $h = sess($n2);
	my ($o, $e) = xq($h, "$SER LOCK TABLE kingres.xg_gate_lock IN EXCLUSIVE MODE; SELECT kingres.xg_enter();");
	die "holder: $e" if $e ne '';
	return $h;
}

# --- a fresh gate wait that ends in an error is caught in a savepoint: the transaction is doomed -------------------------------------------
for my $how ('statement_timeout', 'pg_cancel_backend')
{
	$n1->safe_psql('postgres', 'UPDATE public.kv SET val = 1000');
	my $h = holder();
	my $q = sess($n1);
	my ($o, $e);
	my $canceller;
	if ($how eq 'statement_timeout')
	{
		($o, $e) = one($q, "$SER $HINT SET LOCAL statement_timeout = 700; SAVEPOINT a; " . rd($x1));
	}
	else
	{
		$canceller = start_psql($n1, q{SELECT pg_sleep(1); SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE query LIKE '%cancelme%' AND pid <> pg_backend_pid()});
		($o, $e) = one($q, "$SER $HINT SAVEPOINT a; /* cancelme */ " . rd($x1));
	}
	like($e, qr/canceling statement/, "$how: the gate wait ends with the cancel error");
	xq($h, 'COMMIT;'); $h->quit;
	($o, $e) = one($q, 'ROLLBACK TO SAVEPOINT a; ' . rd($x1));
	unlike($o, qr/^\d+$/, "$how: after the savepoint the next read does not return a value");
	like($e, qr/could not serialize access/, "$how: it is a 40001 (the transaction is doomed)");
	($o, $e) = one($q, 'COMMIT;');
	xq($q, 'ROLLBACK;'); $q->quit;
	finish_psql($canceller) if $canceller;
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE relation = 'kingres.xg_gate'::regclass AND granted}), '0', "$how: no gate is left held on node 2");
}

# --- a remote branch ended by the idle bound of its own node -------------------------------------------------------------------------------
{
	$n3->safe_psql('postgres', "ALTER DATABASE postgres SET idle_in_transaction_session_timeout = '1500ms'");
	my $s = sess($n1);
	my ($o, $e) = one($s, "$SER $HINT " . rd($x2));
	is($e, '', 'remote idle bound: a transaction holds a gated branch on node 3');
	($o, $e) = one($s, 'SELECT pg_sleep(3);');
	is($e, '', 'remote idle bound: the origin runs a long statement, the branch idles on node 3 and its node ends it');
	($o, $e) = one($s, rd($x2));
	like($e, qr/could not serialize access/, 'remote idle bound: the lost gated branch reaches the client as 40001') or diag($e);
	xq($s, 'ROLLBACK;'); $s->quit;
	$n3->safe_psql('postgres', 'ALTER DATABASE postgres RESET idle_in_transaction_session_timeout');
}

# --- the idle bound of the origin: 25P03 --------------------------------------------------------------------------------------------------------
{
	$n1->safe_psql('postgres', "ALTER SYSTEM SET log_error_verbosity = 'verbose'");
	$n1->safe_psql('postgres', 'SELECT pg_reload_conf()');
	my $s = sess($n1);
	my ($o, $e) = one($s, "SET kingres_shard.xg_idle_timeout = 1500; $SER $HINT " . rd($x1));
	is($e, '', 'origin idle bound: a cross-group transaction idles');
	sleep 3;
	eval { ($o, $e) = one($s, 'SELECT 1;'); };
	my $log = slurp_file($n1->logfile);
	like($log, qr/25P03/, 'origin idle bound: the origin session was ended with SQLSTATE 25P03');
	eval { $s->quit };
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE relation = 'kingres.xg_gate'::regclass AND granted}), '0', 'origin idle bound: the gate of group 1 is free');
}

# --- T1.22: no user read goes to a standby --------------------------------------------------------------------------------------------------
{
	my $s2 = make_standby($n2, 'xgc_s2');
	my $sid = register_standby($n1, $s2, 1);
	wait_catchup($n2, $s2);
	my ($rc, $out, $err) = run_sql($s2, 'SELECT count(*) FROM public.kv WHERE id = ' . $x1);
	my $mark = -s $s2->logfile;
	my $s = sess($n1);
	for my $sql (rd($x1), 'SELECT count(*) FROM public.kv;', 'SELECT sum(val) FROM public.kv;', "UPDATE public.kv SET val = val + 1 WHERE id IN ($x0, $x1, $x2);", 'SELECT count(*) FROM public.kv a JOIN public.kv b ON a.val = b.val;')
	{
		my ($o, $e) = one($s, "$SER $HINT $sql COMMIT;");
		unlike($e, qr/ERROR|FATAL/, "T1.22: $sql") or diag($e);
	}
	$s->quit;
	open(my $fh, '<', $s2->logfile) or die;
	seek($fh, $mark, 0);
	local $/;
	my $new = <$fh>;
	close($fh);
	unlike($new, qr/public\.kv/, 'T1.22: the standby of group 1 saw no statement on the user table from the enforce transactions');
	like(slurp_file($s2->logfile), qr/public\.kv/, 'T1.22: (control) the statement run on the standby itself is in its log');
}
done_testing();
