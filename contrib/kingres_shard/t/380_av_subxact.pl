# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/380_av_subxact.pl: atomic visibility of distributed transactions, design section 21.1 (L5): a covered statement that fails inside a subtransaction.  The helper
# sessions of a covered statement hold a REPEATABLE READ transaction at every remote node; they end with the statement, and when the statement fails they end in the
# abort callback.  A failure inside a SAVEPOINT or an exception block does not abort the transaction, so the callback of the TRANSACTION does not run: the callback of
# the SUBTRANSACTION (atomic_read.c, av_subxact_callback) ends them.  Without it the helper sessions stay "idle in transaction" at every node for as long as the user's
# transaction goes on, hold a snapshot (and so block the cleaning of the old row versions) and the next covered statement finds a helper that is not its own.
#
# The scope is "statements" (a transaction block is covered).  The failure is made by a fault point inside the fragment scan, after the helper sessions were opened
# and the cursors declared (frag_after_declare, the action error).
#
#   A. the control: a covered statement ends its helper sessions when it succeeds (no idle in transaction)
#   B. a statement that fails inside a SAVEPOINT: the helper sessions are gone at once (before the savepoint is released), the transaction goes on, and the statement
#      after ROLLBACK TO is covered and right
#   C. the same in a PL/pgSQL exception block (a subtransaction that the user does not name): nothing is left after the block.  This step cannot show the
#      callback of the subtransaction: a statement that runs inside a DO block or a function is never covered (av_ExecutorStart: run_depth, util_depth), so it
#      opens no helper session and the count inside the open block is the same with and without the callback (checked by hand with the callback emptied).
#      The sessions seen idle there belong to the user's transaction.  Only B, whose statement is a top-level statement in a named savepoint, reaches the
#      callback.
#   D. several failures in a row do not accumulate sessions, and nothing is left at the end (prepared transactions, cursors, idle in transaction)
#
# Mutant (owed, by hand): empty the body of av_subxact_callback; B must fail on the count of idle sessions inside the open block (C and D cannot).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use IPC::Run ();
use KingresShardTest qw(make_cluster run_sql prepared_count);
use AvTest qw(av_configure av_enable av_counter);

my @nodes = make_cluster('avs5', 3, extra => "kingres_shard.enable_partial_aggregation = on
");
my ($n1, $n2, $n3) = @nodes;
$n1->safe_psql('postgres', q{
	CREATE TABLE public.d (id int PRIMARY KEY, v int NOT NULL);
	SELECT kingres.create_distributed_table('public.d', 'id', bucket_count => 12);
	INSERT INTO public.d SELECT g, g FROM generate_series(1, 300) g;
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);
av_enable('record', 'autocommit', @nodes);
av_enable('enforce', 'statements', @nodes);

my $q = q{SELECT count(*) || ',' || sum(v) FROM public.d};
my $TRUE = '300,' . 300 * 301 / 2;
like($n1->safe_psql('postgres', "BEGIN; EXPLAIN (COSTS OFF) $q; COMMIT"), qr/Atomic visibility: enforce, covered \(groups: 3\)/, 'the statement is covered inside a transaction block');

# the helper transactions open at the remote nodes: a session of the user kingres_shard uses that is idle in a transaction (as t/372 and t/373 count them)
sub idle
{
	my ($n) = @_;
	return $n->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%'});
}
# a script in one psql session: the failures are made with the fault point of the fragment scan, which is set for the session
my $fail = q{SET kingres_shard.fault_injection = 'frag_after_declare:error';};
my $ok   = q{SET kingres_shard.fault_injection = '';};

# A
{
	is($n1->safe_psql('postgres', "BEGIN; $q; COMMIT"), $TRUE, 'A: the statement is right in a transaction block');
	is(idle($_), '0', 'A: no helper transaction is left on ' . $_->name) for ($n2, $n3);
}

# B: the block goes on after the failed statement; the helper sessions of the failed statement are counted from another session while the block is still open
# (a psql script, so that the statements after the error run: psql -c would drop them)
{
	my $script = "$PostgreSQL::Test::Utils::tmp_check/avs5_b_$$.sql";
	append_to_file($script, "BEGIN;\nSAVEPOINT s1;\n$fail\n$q;\nROLLBACK TO s1;\n$ok\nSELECT 'after' AS marker;\nSELECT pg_sleep(4);\n$q;\nCOMMIT;\n");
	my ($out, $err) = ('', '');
	my $h = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres', '-f', $script ], '>', \$out, '2>', \$err);
	my $deadline = time() + 30;
	while (time() < $deadline && $out !~ /after/)
	{
		$h->pump_nb;
		select(undef, undef, undef, 0.05);
	}
	like($out, qr/after/, 'B: the block goes on after the failed statement (the savepoint was rolled back to)');
	# the block sleeps for 4 s: the helper sessions of the failed statement must be gone by now
	for my $n ($n2, $n3)
	{
		is(idle($n), '0', 'B: no helper session of the failed statement is open on ' . $n->name . ' while the block is open');
	}
	$h->finish;
	like($err, qr/injected|fault/i, 'B: and the statement in the savepoint failed') or diag($err);
	like($out, qr/\Q$TRUE\E/, 'B: the statement after ROLLBACK TO is covered and right') or diag($out);
	is(idle($_), '0', 'B: and nothing is left after the block on ' . $_->name) for ($n2, $n3);
}

# C
{
	my $fn = q{DO $$ BEGIN
		SET LOCAL kingres_shard.fault_injection = 'frag_after_declare:error';
		BEGIN
			PERFORM count(*) FROM public.d;
		EXCEPTION WHEN OTHERS THEN
			RAISE NOTICE 'caught';
		END;
		SET LOCAL kingres_shard.fault_injection = '';
	END $$;};
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; $fn $q; COMMIT;", on_error_stop => 0);
	is($rc, 0, 'C: an exception block that catches the failure of a covered statement') or diag($err);
	is(idle($_), '0', 'C: no helper transaction is left on ' . $_->name) for ($n2, $n3);
}

# D
{
	my $script = 'BEGIN;' . join('', map { "SAVEPOINT s$_; $fail $q; ROLLBACK TO s$_; $ok" } 1 .. 20) . "$q; COMMIT;";
	my ($rc, $out, $err) = run_sql($n1, join("
", split(/(?<=;)/, $script)), on_error_stop => 0);
	like($out, qr/\Q$TRUE\E/, 'D: twenty failures in a row, and the last statement is right') or diag($out . $err);
	is(idle($_), '0', 'D: no helper transaction is left on ' . $_->name) for ($n2, $n3);
	is(prepared_count($_), '0', 'D: nothing is prepared on ' . $_->name) for @nodes;
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM pg_cursors}), '0', 'D: no cursor is left on node 1');
	my $sessions = $n2->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' AND pid <> pg_backend_pid()});
	cmp_ok($sessions, '<', 10, "D: the helper sessions did not pile up ($sessions client sessions on node 2)");
}

done_testing();
