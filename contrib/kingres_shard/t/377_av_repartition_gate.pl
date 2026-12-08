# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/377_av_repartition_gate.pl: atomic visibility of distributed transactions, design section 21 (B12, N3): a covered statement avoids the repartitioned join.
# A repartitioned join moves rows between the groups through sessions that are not the validated helper sessions of the statement, so the planner of a database
# in the mode enforce must not make that plan for a statement that is a candidate for coverage; the complete scan (the row-moving distributed scan, ADR 0022)
# answers instead and is covered.  The gate is at the three places of fragment_scan.c that make a repartitioned plan (AV_NO_REPART), and the user who forces the
# plan (kingres_shard.enable_repartition_join = force) keeps it: that statement is not covered, and EXPLAIN says so.
#
#   A. the control: with the mode off the join on a column that is not the distribution column IS repartitioned (the fixture makes the plan; without this
#      step the rest proves nothing)
#   B. in the mode enforce the same statement has no repartitioned join, EXPLAIN says it is covered, and the answer equals the answer of the mode off
#   C. kingres_shard.atomic_visibility_avoid_repartition = off lifts the gate (the plan is repartitioned again and the statement is not covered)
#   D. force is not gated (the user asked): the plan is repartitioned, EXPLAIN says "not covered: repartitioned join", the answer is still right
#   E. the gate does not apply where it must not: a statement in a transaction block under the scope autocommit, and the kill switch, keep the repartitioned plan
#
# Mutant (owed, by hand): remove AV_NO_REPART() from the three tests in fragment_scan.c (lines of kingres_shard_enable_repartition_join != KS_REPART_OFF);
# step B must then fail (the plan is repartitioned and not covered).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql);
use AvTest qw(av_configure av_enable av_counter);

my @nodes = make_cluster('avr', 3, extra => "kingres_shard.enable_repartition_join = on\nkingres_shard.enable_partial_aggregation = on\n");
my ($n1, $n2, $n3) = @nodes;
my $RJ = 'Pushed: repartitioned join';

# the fixture of t/365: a big preserved table and a small dimension on the nullable side, so that the cost chooses the repartitioned join (the dimension sent whole) under the setting "on" (the control A fails loudly when it does not)
$n1->safe_psql('postgres', q{
	CREATE TABLE public.o (id int PRIMARY KEY, cust int, amount int, note text);
	SELECT kingres.create_distributed_table('public.o', 'id', bucket_count => 12);
	CREATE TABLE public.cu (id int PRIMARY KEY, region int, name text);
	SELECT kingres.create_distributed_table('public.cu', 'id', colocate_with => 'public.o');
	INSERT INTO public.cu SELECT g, g % 5, 'c' || g FROM generate_series(1, 30) g;
	INSERT INTO public.o SELECT g, 1 + g % 30, g % 97, 'n' || (g % 20) FROM generate_series(1, 30000) g;
});
$_->safe_psql('postgres', 'ANALYZE') for @nodes;
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);

my $join = q{SELECT cu.region, count(*), count(cu.id) FROM public.o LEFT JOIN public.cu ON cu.id = o.cust GROUP BY cu.region ORDER BY 1};
sub plan_of
{
	my ($node, $sql, $pre) = @_;
	my ($rc, $out, $err) = run_sql($node, ($pre // '') . "EXPLAIN (COSTS OFF) $sql");
	return $rc == 0 ? $out : "ERROR: $err";
}
sub answer_of
{
	my ($node, $sql, $pre) = @_;
	my ($rc, $out, $err) = run_sql($node, ($pre // '') . $sql);
	return $rc == 0 ? $out : "ERROR: $err";
}

# A. the control, mode off
my $want;
{
	my $plan = plan_of($n1, $join);
	like($plan, qr/\Q$RJ\E/, 'A: with the mode off the join on a column that is not the distribution column is repartitioned (the fixture makes the plan)')
	  or BAIL_OUT('the fixture does not make a repartitioned plan: B12 is not tested');
	$want = answer_of($n1, $join);
	unlike($want, qr/ERROR/, 'A: and it answers');
}

av_enable('record', 'autocommit', @nodes);
av_enable('enforce', 'autocommit', @nodes);

# B. enforce: no repartitioned join, covered, the same answer
{
	my $plan = plan_of($n1, $join);
	unlike($plan, qr/\Q$RJ\E/, 'B: in enforce the planner makes no repartitioned join');
	like($plan, qr/Atomic visibility: enforce, covered \(groups: 3\)/, 'B: and EXPLAIN says the statement is covered');
	my $ok = av_counter($n1, 'av_validations_total', 'ok') + av_counter($n1, 'av_validations_total', 'retaken');
	is(answer_of($n1, $join), $want, 'B: the answer equals the answer of the mode off');
	is(av_counter($n1, 'av_validations_total', 'ok') + av_counter($n1, 'av_validations_total', 'retaken'), $ok + 1, 'B: the statement was validated');
	for my $n ($n2, $n3)
	{
		is(plan_of($n, $join) =~ /\Q$RJ\E/ ? 'repartitioned' : 'complete', 'complete', 'B: every node makes the same decision (' . $n->name . ')');
	}
}

# C. the setting lifts the gate
{
	my $pre = 'SET kingres_shard.atomic_visibility_avoid_repartition = off; ';
	my $plan = plan_of($n1, $join, $pre);
	like($plan, qr/\Q$RJ\E/, 'C: with kingres_shard.atomic_visibility_avoid_repartition off the plan is repartitioned again');
	like($plan, qr/Atomic visibility: enforce, not covered: repartitioned join/, 'C: and EXPLAIN says that it is not covered');
}

# D. force is the user's own decision
{
	my $pre = 'SET kingres_shard.enable_repartition_join = force; ';
	my $plan = plan_of($n1, $join, $pre);
	like($plan, qr/\Q$RJ\E/, 'D: force keeps the repartitioned join');
	like($plan, qr/Atomic visibility: enforce, not covered: repartitioned join/, 'D: and the statement is not covered, EXPLAIN says so');
	my $got = answer_of($n1, $join, $pre);
	$got =~ s/^SET\n//;
	is($got, $want, 'D: the answer is the same');
}

# E. where the gate does not apply
{
	my $plan = $n1->safe_psql('postgres', "BEGIN; EXPLAIN (COSTS OFF) $join; COMMIT");
	like($plan, qr/\Q$RJ\E/, 'E: a statement in a transaction block under the scope autocommit is not covered, so its plan is not changed');
	$n1->safe_psql('postgres', q{ALTER SYSTEM SET kingres_shard.atomic_visibility_kill = on});
	$n1->reload;
	$n1->poll_query_until('postgres', q{SELECT current_setting('kingres_shard.atomic_visibility_kill') = 'on'});
	like(plan_of($n1, $join), qr/\Q$RJ\E/, 'E: with the kill switch on the plan is the plan of the mode off');
	$n1->safe_psql('postgres', q{ALTER SYSTEM RESET kingres_shard.atomic_visibility_kill});
	$n1->reload;
	$n1->poll_query_until('postgres', q{SELECT current_setting('kingres_shard.atomic_visibility_kill') = 'off'});
	unlike(plan_of($n1, $join), qr/\Q$RJ\E/, 'E: and the gate is back when it is off again');
}

done_testing();
