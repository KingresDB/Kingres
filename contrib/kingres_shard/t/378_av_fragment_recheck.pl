# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/378_av_fragment_recheck.pl: atomic visibility of distributed transactions, design section 21 (B13, open, and 11.7): the placement check of the start of a fragment scan
# (probe before the DECLAREs, probe after them, fragment_scan.c) when the statement is covered.  A covered statement reads through its helper sessions, whose
# transactions are REPEATABLE READ and whose snapshot is the one the report took (t/372, t/373), so the two probes read the catalogue of a group under the SNAPSHOT of the
# helper.  A switch of a bucket move that commits after that snapshot is therefore not seen by the second probe.  What stops a plan that is older than the switch is the
# first probe and the plan's placement number (KS001), which are checked against the catalogue as the helper sees it.
#
# What the test asserts is the property that matters, not the mechanism: whatever the interleaving, a covered statement returns the TRUE answer or a retryable error
# (KS001, KS023, KS024); never a different answer.  If it ever returns another one, that is the gap that B13 describes (rows that the move copied to the target have
# the apply transaction as their xmin, which is newer than the helper snapshot, so a plan that reads the target partition and not the detached source can miss rows);
# the test then fails and prints what it saw.  The code is not changed by this test.
#
#   A. the control: with the mode off a statement that is held between the first probe and the DECLAREs while a bucket moves gets the true answer or KS001 (t/031)
#   B. the same in enforce, a closed query and a distributed scan, the move switching while the statement is held (the fault points frag_after_probe_before and
#      scan_after_placement): the answer is the true one or a retryable error, and the outcome is printed (diag) so that the owed run records which of the two it is
#   C. the same with the placement changed by hand after the DECLAREs (as t/174): in enforce the second probe cannot see it (the helper snapshot); the answer must
#      be the true one, or KS001
#   D. nothing is left behind: no prepared transaction, no cursor, no helper transaction
#
# The result of B and C decides B13: "refused" says the first probe or the plan number caught the switch; "true answer" says the helper reads the old placement
# consistently; any other answer is a code gap.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql prepared_count wait_for_fault_file start_psql finish_psql);
use AvTest qw(av_configure av_enable);

my $tmp = $PostgreSQL::Test::Utils::tmp_check;
my @nodes = make_cluster('avq', 3, logical => 1, extra => "kingres_shard.enable_partial_aggregation = on\n");
my ($n1, $n2, $n3) = @nodes;
$n1->safe_psql('postgres', q{
	CREATE TABLE public.d (id int PRIMARY KEY, v int NOT NULL);
	SELECT kingres.create_distributed_table('public.d', 'id', bucket_count => 12);
	INSERT INTO public.d SELECT g, g * 3 FROM generate_series(1, 600) g;
});
$_->safe_psql('postgres', 'ANALYZE') for @nodes;
my $COLOC = "(SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.d'::regclass)";
my $TRUE = '600,' . 3 * (600 * 601 / 2);
my $closed = q{SELECT count(*) || ',' || sum(v) FROM public.d};
my $scan   = q{SELECT count(*) || ',' || sum(v) FROM (SELECT id, v FROM public.d WHERE v > 0 OFFSET 0) s};
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);

sub plan_of { my ($n, $sql) = @_; my ($rc, $o, $e) = run_sql($n, "EXPLAIN (COSTS OFF) $sql"); return $rc == 0 ? $o : "ERROR: $e"; }
sub bucket_of_group
{
	my ($g) = @_;
	return $n1->safe_psql('postgres', "SELECT min(bucket) FROM kingres.bucket_map WHERE colocation_id = $COLOC AND group_id = $g");
}
sub set_group
{
	my ($node, $b, $to) = @_;
	$node->safe_psql('postgres', "SET session_replication_role = replica; UPDATE kingres.bucket_map SET group_id = $to WHERE colocation_id = $COLOC AND bucket = $b");
}

# Run $stmt held at $point; $during runs while it waits; returns (stdout, stderr)
sub held
{
	my ($point, $stmt, $during, $tag) = @_;
	my $gate = "$tmp/gate_avq_$tag";
	append_to_file($gate, 'x');
	my $s = start_psql($n1, "\\set VERBOSITY verbose\nSET kingres_shard.fault_injection = '$point:wait:$gate'; $stmt");
	ok(wait_for_fault_file("$gate.reached", 60), "the statement waits at $point ($tag)");
	$during->();
	unlink $gate;
	return finish_psql($s);
}
# the judgement of the property
sub judge
{
	my ($name, $out, $err) = @_;
	$out =~ s/^SET\n//;
	chomp $out;
	if ($out eq $TRUE) { pass("$name: the true answer"); return 'true answer'; }
	if ($out eq '' && $err =~ /KS001|KS023|KS024|bucket map changed/) { pass("$name: refused with a retryable error"); return 'refused'; }
	fail("$name: GAP B13: neither the true answer ($TRUE) nor a retryable error: out='$out' err='$err'");
	return 'GAP';
}

# the switch of a real move, while the statement waits (the move starts and ends inside $during)
my $moves = 0;
sub move_one
{
	my $g = $moves % 2 == 0 ? 1 : 2;			# a bucket of group 1 or 2 goes to group 0 ... and back
	my $b = bucket_of_group($g);
	$n1->safe_psql('postgres', "SELECT kingres.move_bucket($COLOC, $b, 0)");
	$moves++;
	return $b;
}

# A. the control, mode off
{
	for my $q ([ 'closed', $closed, 'frag_after_probe_before' ], [ 'scan', $scan, 'scan_after_placement' ])
	{
		my ($name, $sql, $point) = @$q;
		my ($out, $err) = held($point, $sql, sub { move_one() }, "a_$name");
		judge("A: $name, mode off", $out, $err);
	}
}

av_enable('record', 'autocommit', @nodes);
av_enable('enforce', 'autocommit', @nodes);
like(plan_of($n1, $closed), qr/Atomic visibility: enforce, covered/, 'the statements below are covered');

# B. a real move switches while a covered statement is held after its first probe
my %outcome;
for my $q ([ 'closed', $closed, 'frag_after_probe_before' ], [ 'scan', $scan, 'scan_after_placement' ])
{
	my ($name, $sql, $point) = @$q;
	for my $round (1 .. 2)
	{
		my ($out, $err) = held($point, $sql, sub { move_one() }, "b_${name}_$round");
		$outcome{"B $name $round"} = judge("B: $name, move $round in enforce", $out, $err);
	}
}

# C. the placement of a remote group changed by hand after the DECLAREs (t/174 A): the second probe reads under the helper snapshot
{
	my $b1 = bucket_of_group(1);
	for my $q ([ 'closed', $closed, 'frag_after_declare' ], [ 'scan', $scan, 'scan_after_declare' ])
	{
		my ($name, $sql, $point) = @$q;
		my ($out, $err) = held($point, $sql, sub { set_group($n2, $b1, 2) }, "c_$name");
		set_group($n2, $b1, 1);
		$outcome{"C $name"} = judge("C: $name, placement changed after the DECLAREs in enforce", $out, $err);
	}
}
diag('B13 outcomes (the record of this run): ' . join('; ', map { "$_ = $outcome{$_}" } sort keys %outcome));

# a statement after all of it is right
is(($n1->safe_psql('postgres', $closed)), $TRUE, 'D: the statement answers after the moves');
is(prepared_count($_), 0, 'D: nothing is prepared on ' . $_->name) for @nodes;
is($n1->safe_psql('postgres', q{SELECT count(*) FROM pg_cursors}), 0, 'D: no cursor is left on node 1');
is($_->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%'}), '0', 'D: no helper transaction is left open on ' . $_->name) for @nodes;

done_testing();
