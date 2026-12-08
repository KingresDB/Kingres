# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/372_av_reader.pl: atomic visibility of distributed transactions, increment P8-2 (design/phase8-atomic-visibility.md, 3.4, 4.2, 4.3, 4.8, 9.2): the report of a
# group (candidates, pending prepared transactions, readiness), the lookup, which statements are covered and why one is not, the line of EXPLAIN, the SHADOW of
# the mode observe (one round, counted, the statement runs as without the mode and may still read a fractured state), the counters, the helper sessions that end
# with the statement, and who may call the evidence functions.  The mode enforce is t/373.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group run_sql prepared_count wait_prepared_count wait_for_fault_file start_psql finish_psql);
use AvTest qw(av_configure av_enable av_counter av_wait_ready);

my ($n1, $n2, $n3) = make_cluster('avo', 3);
my @nodes = ($n1, $n2, $n3);

$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);

my %k;
$k{$_} = [ keys_of_group($n1, 1, $_, 20) ] for (0 .. 2);
my $next = 0;
sub fresh { my ($g) = @_; return $k{$g}[$next]; }

# rows in every group, written by distributed transactions (recorded once the mode is on)
av_enable('record', 'autocommit', @nodes);
for my $i (0 .. 2)
{
	my @ks = (fresh(0), fresh(1), fresh(2));
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; " . join(' ', map { "INSERT INTO public.kv VALUES ($_, 'old');" } @ks) . " COMMIT;");
	is($err, '', "transaction $i writes the three groups");
	$next++;
}
my ($ka, $kb) = ($k{1}[0], $k{2}[0]);

# --- the report of a group
av_enable('observe', 'autocommit', @nodes);
{
	my $row = $n2->safe_psql('postgres', q{SELECT group_id || ',' || ready || ',' || ready_now || ',' || cluster_ready || ',' || (settings_hash = expected_hash) || ',' || young
		|| ',' || clock_anomaly || ',' || recording || ',' || (boot_id = kingres.av_boot_id()) FROM kingres.av_report(600000)});
	is($row, '1,true,true,true,true,false,false,true,true', 'the report of node 2: group 1, ready under the snapshot and now, the cluster ready, equal settings, not young, no anomaly, recording');
	cmp_ok($n2->safe_psql('postgres', q{SELECT ready_age_ms FROM kingres.av_report(600000)}), '>', 250, '... and ready for longer than the slop');
	is($n2->safe_psql('postgres', q{SELECT cardinality(pend_ids) FROM kingres.av_report(600000)}), '0', 'nothing is pending when nothing is prepared');
	is($n2->safe_psql('postgres', q{SELECT cardinality(inc_ids) FROM kingres.av_report(600000)}), '0', 'and no incident');
	# a window that covers the recent rows: the rows of the transactions above are older than 600 ms by now, a window of an hour has them all
	is($n2->safe_psql('postgres', q{SELECT cardinality(cand_ids) FROM kingres.av_report(3600000000)}), '3', 'a window of an hour lists the three member rows');
	is($n2->safe_psql('postgres', q{SELECT cardinality(cand_ids) FROM kingres.av_report(1)}), '0', 'a window of a microsecond lists none (the last-prepare mark is older)');
	is($n2->safe_psql('postgres', q{SELECT min(a) > 0 FROM kingres.av_report(3600000000), unnest(cand_ages) a}), 't', 'the ages are positive microseconds');
	is($n2->safe_psql('postgres', q{SELECT kingres.av_lookup(array_agg(dtx_id)) = array_agg(dtx_id) FROM kingres.dtx_member}), 't', 'av_lookup finds the member rows visible to it');
	is($n2->safe_psql('postgres', q{SELECT kingres.av_lookup('{nothing}')::text}), '{}', '... and none that are not there');
}

# --- a decided transaction that a participant still holds prepared is pending (design 4.2, F4 and F5)
my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_$$";
append_to_file($gate, 'x');
my $writer = start_psql($n1,
	"SET kingres_shard.fault_injection = 'between_commit_prepared:wait:$gate'; BEGIN; UPDATE public.kv SET val = 'new' WHERE id IN ($ka, $kb); COMMIT;");
ok(wait_for_fault_file("$gate.reached", 60), 'the writer is held between its two COMMIT PREPARED');
my ($held) = grep { prepared_count($_) eq '1' } ($n2, $n3);
ok(defined $held, 'one participant still holds its part prepared');
{
	my $row = $held->safe_psql('postgres', q{SELECT cardinality(pend_ids) || ',' || pend_ids[1] || ',' || pend_parts[1] FROM kingres.av_report(600000)});
	like($row, qr/^1,kingres_h0_[0-9]+_[0-9]+_[0-9]+_p0\.1\.2,0\.1\.2$/, 'the report of the participant names the prepared transaction and its participants from the name');
	my $other = ($held == $n2) ? $n3 : $n2;
	is($other->safe_psql('postgres', q{SELECT cardinality(pend_ids) FROM kingres.av_report(600000)}), '0', 'the participant that committed has nothing pending');
	is($other->safe_psql('postgres', q{SELECT cardinality(cand_ids) FROM kingres.av_report(3600000000)}), '4', '... and has the member row of the decided transaction');
	is($held->safe_psql('postgres', q{SELECT cardinality(cand_ids) FROM kingres.av_report(3600000000)}), '3', 'the other has not (its row is in the prepared transaction)');
	is($held->safe_psql('postgres', q{SELECT cardinality(pend_ids) FROM kingres.av_report(3600000000)}), '1', 'one pending whatever the window');
}

# --- the shadow of the mode observe: the statement runs as without the mode and may read a fractured state; the shadow counts what it saw
{
	my $q = "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($ka, $kb)";
	my $shadow = av_counter($n1, 'av_shadow_violations_total');
	my $rounds = av_counter($n1, 'av_rounds_count');
	my ($rc, $out, $err) = run_sql($n1, $q);
	is($err, '', 'a statement over two groups runs in observe');
	like($out, qr/^(new,old|old,new)$/, 'and reads a fractured state (the anomaly is real): the decided update is visible at one group and not at the other');
	cmp_ok(av_counter($n1, 'av_shadow_violations_total'), '>', $shadow, 'the shadow counted the violation');
	is(av_counter($n1, 'av_rounds_count'), $rounds + 1, 'and one statement of rounds');
	is(av_counter($n1, 'av_rounds_sum') - 0 >= 1 ? 1 : 0, 1, 'with at least one round');
}
unlink $gate;
{
	my ($out, $err) = finish_psql($writer);
	is($err, '', 'the writer finishes');
	ok(wait_prepared_count($n2, 0) && wait_prepared_count($n3, 0), 'the second phase is done');
	my $q = "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($ka, $kb)";
	is($n1->safe_psql('postgres', $q), 'new,new', 'both groups show the update afterwards');
	my $shadow = av_counter($n1, 'av_shadow_violations_total');
	is($n1->safe_psql('postgres', $q), 'new,new', 'a statement with nothing in flight reads the same');
	is(av_counter($n1, 'av_shadow_violations_total'), $shadow, '... and the shadow sees no violation');
}

# --- which statements are covered, and EXPLAIN says so
{
	my $scan = 'SELECT count(*) FROM public.kv';
	my $plan = $n1->safe_psql('postgres', "EXPLAIN (COSTS OFF) $scan");
	like($plan, qr/Atomic visibility: observe, covered \(groups: 3\)/, 'EXPLAIN of a statement over three groups');
	$plan = $n1->safe_psql('postgres', "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) $scan");
	like($plan, qr/Atomic visibility: observe, covered \(groups: 3\), rounds 1, waited [0-9.]+ ms, violations seen 0/, 'EXPLAIN ANALYZE adds the rounds, the wait and the violations');
	is($n1->safe_psql('postgres', $scan), '9', 'the answer is the same with the shadow');
	$plan = $n1->safe_psql('postgres', "EXPLAIN (COSTS OFF) SELECT * FROM public.kv WHERE id = $ka");
	like($plan, qr/Atomic visibility: observe, not covered: single group/, 'a statement for one remote group is not covered (single group)');
	$plan = $n1->safe_psql('postgres', "BEGIN; EXPLAIN (COSTS OFF) $scan; COMMIT");
	like($plan, qr/Atomic visibility: observe, not covered: transaction block \(scope autocommit\)/, 'in a transaction block with the scope autocommit it is not covered');
	$plan = $n1->safe_psql('postgres', "BEGIN ISOLATION LEVEL REPEATABLE READ; EXPLAIN (COSTS OFF) $scan; COMMIT");
	like($plan, qr/not covered: isolation level|not covered: transaction block/, 'REPEATABLE READ is not covered');
	$plan = $n1->safe_psql('postgres', "SELECT * FROM kingres.av_set_kill(true)") . $n1->safe_psql('postgres', "SELECT 1");
	ok($n1->poll_query_until('postgres', q{SELECT kill FROM kingres.av_node_status()}), 'the kill switch is on');
	$plan = $n1->safe_psql('postgres', "EXPLAIN (COSTS OFF) $scan");
	like($plan, qr/Atomic visibility: observe, not covered: kill switch/, 'with the kill switch the statement is not covered and says so');
	$n1->safe_psql('postgres', "SELECT kingres.av_set_kill(false)");
	ok($n1->poll_query_until('postgres', q{SELECT NOT kill FROM kingres.av_node_status()}), 'the kill switch is off');
	$plan = $n1->safe_psql('postgres', "EXPLAIN (COSTS OFF) SELECT count(*) FROM public.kv WHERE id IN (SELECT id FROM public.kv)");
	like($plan, qr/Atomic visibility:/, 'a join of the table with itself is covered or says why not');
}

# --- the counters of the reasons
{
	my $before = av_counter($n1, 'av_statements_not_covered_total', 'single group');
	$n1->safe_psql('postgres', "SELECT * FROM public.kv WHERE id = $ka");
	is(av_counter($n1, 'av_statements_not_covered_total', 'single group'), $before + 1, 'a statement for one group counts as single group');
	$before = av_counter($n1, 'av_statements_not_covered_total', 'transaction has written');
	$n1->safe_psql('postgres', "BEGIN; SELECT count(*) FROM public.kv; COMMIT");
	is(av_counter($n1, 'av_statements_not_covered_total', 'transaction has written'), $before + 1, 'a statement of a transaction block with the scope autocommit counts under transaction has written');
	$before = av_counter($n1, 'av_statements_not_covered_total', 'kill switch');
	$n1->safe_psql('postgres', "SELECT kingres.av_set_kill(true)");
	$n1->poll_query_until('postgres', q{SELECT kill FROM kingres.av_node_status()});
	$n1->safe_psql('postgres', "SELECT count(*) FROM public.kv");
	is(av_counter($n1, 'av_statements_not_covered_total', 'kill switch'), $before + 1, 'and a statement under the kill switch counts as such');
	$n1->safe_psql('postgres', "SELECT kingres.av_set_kill(false)");
	$n1->poll_query_until('postgres', q{SELECT NOT kill FROM kingres.av_node_status()});
}

# --- the helper sessions end with the statement: nothing is left idle in transaction
{
	$n1->safe_psql('postgres', "SELECT count(*) FROM public.kv");
	for my $n ($n2, $n3)
	{
		is($n->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%'}), '0', 'no helper transaction is left open on ' . $n->name);
	}
}

# --- statements that are not the business of the mode
{
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM generate_series(1, 5)}), '5', 'a statement with no scan of the extension runs as always');
	my $before = av_counter($n1, 'av_statements_not_covered_total');
	$n1->safe_psql('postgres', q{SELECT count(*) FROM generate_series(1, 5)});
	is(av_counter($n1, 'av_statements_not_covered_total'), $before, 'and is not counted');
}

# --- the evidence is for node sessions and superusers
{
	$n1->safe_psql('postgres', q{CREATE ROLE av_plain3 LOGIN});
	for my $call (q{SELECT * FROM kingres.av_report(1)}, q{SELECT kingres.av_lookup('{a}')}, q{SELECT kingres.internal_av_latest('1'::xid8, 0)})
	{
		my ($rc, $out, $err) = run_sql($n1, $call, extra_params => ['-U', 'av_plain3', '-v', 'VERBOSITY=verbose']);
		like($err, qr/42501/, "a plain role is refused: $call");
	}
}

done_testing();
