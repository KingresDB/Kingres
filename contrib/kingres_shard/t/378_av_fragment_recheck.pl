# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/378_av_fragment_recheck.pl: atomic visibility of distributed transactions, design section 21 (B13): a covered statement and a bucket move whose switch commits after the
# helper snapshot of the statement.  The danger: the helper transaction is REPEATABLE READ with the snapshot S of the report; the rows that the move's apply wrote into the
# target partition have an xmin newer than S, so a DECLARE that is planned on the NEW layout (the planner reads the partition list with a catalogue snapshot, which is the newest)
# reads the target and not the detached source, and misses rows that were committed before S.  That would be a short answer.
#
# What stops it (the analysis of B13, read from the code; this test drives each of the orders and says which protection it relied on):
#   1. the two placement probes do NOT read under the helper snapshot: they read the latest committed catalogue (GetLatestSnapshot in kingres_shard_placement_hash_now and in
#      the partition identity probe).  The statement is planned BEFORE the helper snapshot, so its placement number is older than any switch that commits after S, and
#      the FIRST probe refuses it with KS001.
#   2. the number carries a per-colocation epoch that every switch increments, so a bucket that moves away and back (the placement returns, the epoch does not) and two moves
#      that cancel on one node (the partition count of the node is unchanged) are refused too.
#   3. the second probe (after the DECLAREs), the marker check in the planner of the helper, and check_partitions_in_snapshot (SQLSTATE 40001 when the node has more partitions
#      in the latest snapshot than in the transaction snapshot; it only compares counts, so it does not see two moves that cancel on one node) stand behind the first.
# Residual, not excluded by reading: the switch commits through the two-phase commit one participant after the other, so the origin can plan on the new placement while a node X
# still holds the switch prepared; if X commits after its helper snapshot and before its first probe, the probes agree with the plan.  Row F drives exactly that, and what
# must hold is the true answer or a retryable error; the atomic-visibility validation of the report is the intended guard and F is the test of it.
#
#   A. the control, mode off: a statement held between its plan and the first probe (before_probe) while a bucket moves is refused (the plan number, 1)
#   B. enforce, held at av_acquire_gap (the helper sessions have their snapshots, the local snapshot is not taken) and at before_probe, while ONE move completes: KS001
#   C. the same while a bucket moves away and back (the placement returns) and while two moves cancel on one node: KS001 (the epoch, 2)
#   D. the placement of a remote group changed by hand after the DECLAREs (t/174): the second probe reads the latest state, so it is refused (not "the helper reads the old placement")
#   F. the switch-commit skew: the origin sees the new placement, node 2 still holds the switch as a prepared transaction, the statement takes its snapshot, node 2 then commits:
#      the true answer or a retryable error (the residual)
#   G. nothing is left behind
#
# A statement that returns another answer than the true one is the gap, and the test fails with GAP B13 and what it saw.  The code is not changed by this test.
#
# Mutant (owed, by hand, one at a time, rebuilt into a private install): (m-a) remove the epoch term from the placement hash (catalog.c, epoch_term added to the hash): C must see the
# away-and-back statement answer wrongly or the cancelling statement fail with 40001 or answer wrongly instead of KS001; (m-b) make the first probe compare nothing
# (placement_check.c, probe_read_before: do not raise on a difference): B must fail, by a short answer or by a later check (40001, or KS001 from the second probe) and the test then says which
# protection was the one that held.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use IPC::Run;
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
my $RETRY  = qr/KS001|KS023|KS024|40001|could not serialize|bucket map changed/;
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);

sub plan_of { my ($n, $sql) = @_; my ($rc, $o, $e) = run_sql($n, "EXPLAIN (COSTS OFF) $sql"); return $rc == 0 ? $o : "ERROR: $e"; }
sub bucket_of_group
{
	my ($g) = @_;
	return $n1->safe_psql('postgres', "SELECT min(bucket) FROM kingres.bucket_map WHERE colocation_id = $COLOC AND group_id = $g");
}
# the remote group (not the origin group 0: the held statement holds locks on the partitions of the origin, which would keep a switch there from ever committing) with the most (or the fewest) buckets
sub extreme_group
{
	my ($dir) = @_;
	# on equal counts the two ends must still be two different groups: the tie goes opposite ways
	my $tie = $dir eq 'DESC' ? 'ASC' : 'DESC';
	return $n1->safe_psql('postgres', "SELECT group_id FROM kingres.bucket_map WHERE colocation_id = $COLOC AND group_id <> 0 GROUP BY group_id ORDER BY count(*) $dir, group_id $tie LIMIT 1");
}
sub move_bucket { my ($b, $to) = @_; $n1->safe_psql('postgres', "SELECT kingres.move_bucket($COLOC, $b, $to)"); }
sub set_group
{
	my ($node, $b, $to) = @_;
	$node->safe_psql('postgres', "SET session_replication_role = replica; UPDATE kingres.bucket_map SET group_id = $to WHERE colocation_id = $COLOC AND bucket = $b");
}

# the moves that run to completion while a statement is held
my %moves = (
	'one move' => sub {
		my ($big, $small) = (extreme_group('DESC'), extreme_group('ASC'));
		move_bucket(bucket_of_group($big), $small);
	},
	'away and back' => sub {
		my ($big, $small) = (extreme_group('DESC'), extreme_group('ASC'));
		my $b = bucket_of_group($big);
		move_bucket($b, $small);
		move_bucket($b, $big);
	},
	'two moves that cancel on one node' => sub {
		my ($big, $small) = (extreme_group('DESC'), extreme_group('ASC'));
		my ($x, $y) = (bucket_of_group($big), bucket_of_group($small));
		move_bucket($x, $small);		# the node of $small gets a partition ...
		move_bucket($y, $big);			# ... and loses one: its partition count is what it was
	},
);

# Run $stmt held at $point; $during runs while it waits; returns (stdout, stderr)
sub held
{
	my ($point, $stmt, $during, $tag) = @_;
	my $gate = "$tmp/gate_avq_$tag";
	append_to_file($gate, 'x');
	# the statement runs alone, as an autocommit statement (a multi-statement string is a transaction block, which the scope 'autocommit' does not cover), with the fault point as a
	# connection option and the verbose error output (SQLSTATE and the code in the text)
	my ($out, $err) = ('', '');
	my $s;
	{
		local $ENV{PGOPTIONS} = "-c kingres_shard.fault_injection=$point:wait:$gate";
		$s = { h => IPC::Run::start([ 'psql', '-X', '-At', '-v', 'VERBOSITY=verbose', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres', '-c', $stmt ], '>', \$out, '2>', \$err), out => \$out, err => \$err };
	}
	ok(wait_for_fault_file("$gate.reached", 60), "the statement waits at $point ($tag)");
	$during->();
	unlink $gate;
	return finish_psql($s);
}
sub clean { my ($out) = @_; chomp $out; return $out; }
# the statement was planned before the move, so it must be refused (strict); anything but the true answer or a retryable error is the gap
sub judge_refused
{
	my ($name, $out, $err) = @_;
	$out = clean($out);
	if ($out eq '' && $err =~ /KS001/) { pass("$name: refused with KS001"); return 'KS001'; }
	if ($out eq '' && $err =~ $RETRY) { pass("$name: refused with a retryable error that is not KS001 (another check held)"); diag("$name: $err"); return 'other check'; }
	if ($out eq $TRUE) { fail("$name: answered although its plan is older than the switch (the true answer, but the plan number did not refuse it)"); return 'answered'; }
	fail("$name: GAP B13: a short or wrong answer: out='$out' err='$err'");
	return 'GAP';
}
# the residual: the true answer or a retryable error
sub judge_either
{
	my ($name, $out, $err) = @_;
	$out = clean($out);
	if ($out eq $TRUE) { pass("$name: the true answer"); return 'true answer'; }
	if ($out eq '' && $err =~ $RETRY) { pass("$name: refused with a retryable error"); return 'refused'; }
	fail("$name: GAP B13: neither the true answer ($TRUE) nor a retryable error: out='$out' err='$err'");
	return 'GAP';
}

# A. the control, mode off: held between the plan and the first probe
my %outcome;
for my $q ([ 'closed', $closed, 'frag_before_probe' ], [ 'scan', $scan, 'scan_before_probe' ])
{
	my ($name, $sql, $point) = @$q;
	my ($out, $err) = held($point, $sql, $moves{'one move'}, "a_$name");
	$outcome{"A $name"} = judge_refused("A: $name, mode off, held at $point", $out, $err);
}

av_enable('record', 'autocommit', @nodes);
av_enable('enforce', 'autocommit', @nodes);
like(plan_of($n1, $closed), qr/Atomic visibility: enforce, covered/, 'the statements below are covered');

# B and C. the statement is planned, then held; the move (or the moves) complete; the statement goes on
for my $mv ('one move', 'away and back', 'two moves that cancel on one node')
{
	for my $q ([ 'closed', $closed, 'av_acquire_gap' ], [ 'closed', $closed, 'frag_before_probe' ], [ 'scan', $scan, 'av_acquire_gap' ])
	{
		next if $mv ne 'one move' && $q->[0] eq 'scan';		# the scan is tried with one move only
		my ($name, $sql, $point) = @$q;
		(my $tag = "b_${name}_${point}_$mv") =~ tr/ /_/;
		my ($out, $err) = held($point, $sql, $moves{$mv}, $tag);
		$outcome{"B/C $name $point '$mv'"} = judge_refused("B/C: $name held at $point, $mv, in enforce", $out, $err);
	}
}

# D. the placement of a remote group changed by hand after the DECLAREs (t/174 A): the second probe reads the latest state
{
	my $b1 = bucket_of_group(1);
	for my $q ([ 'closed', $closed, 'frag_after_declare' ], [ 'scan', $scan, 'scan_after_declare' ])
	{
		my ($name, $sql, $point) = @$q;
		my ($out, $err) = held($point, $sql, sub { set_group($n2, $b1, 2) }, "d_$name");
		set_group($n2, $b1, 1);
		$outcome{"D $name"} = judge_refused("D: $name, placement changed by hand after the DECLAREs in enforce", $out, $err);
	}
}

# F. the switch-commit skew.  The move is held after the commit of the coordinator (node 1, the origin of the statement) and before the first COMMIT PREPARED: node 1 has the new
# layout, nodes 2 and 3 hold the switch prepared.  The statement is planned now (on the new placement) and held after its helper snapshots; then the prepared switch is committed at
# the nodes, so the commit lands after the snapshots and before the first probe.
{
	my ($big, $small) = (extreme_group('DESC'), extreme_group('ASC'));
	my $b = bucket_of_group($big);
	my $mgate = "$tmp/gate_avq_move_$$";
	append_to_file($mgate, 'x');
	my $mv = start_psql($n1, "SET kingres_shard.fault_injection = 'after_commit\@switch:wait:$mgate'; SELECT kingres.move_bucket($COLOC, $b, $small);");
	ok(wait_for_fault_file("$mgate.reached", 120), 'F: the switch is held after the commit of the coordinator');
	my $committed = 0;
	my ($out, $err) = held('av_acquire_gap', $closed, sub {
		for my $n ($n2, $n3)
		{
			my @gids = split /\n/, $n->safe_psql('postgres', q{SELECT gid FROM pg_prepared_xacts WHERE gid LIKE 'kingres\_%'});
			$n->safe_psql('postgres', "COMMIT PREPARED '$_'") for @gids;
			$committed += @gids;
		}
	}, 'f_skew');
	cmp_ok($committed, '>', 0, 'F: the skew was real: the switch was prepared at the nodes when the statement had its snapshots');
	$outcome{'F skew'} = judge_either('F: the switch commits at the nodes after the helper snapshots', $out, $err);
	unlink $mgate;
	my ($mo, $me) = finish_psql($mv);
	diag("F: the held move ended with: $me") if $me ne '';
}
diag('B13 outcomes (the record of this run): ' . join('; ', map { "$_ = $outcome{$_}" } sort keys %outcome));

# G. a statement after all of it is right, and nothing is left
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
is($n1->safe_psql('postgres', $closed), $TRUE, 'G: the statement answers after the moves');
is(prepared_count($_), 0, 'G: nothing is prepared on ' . $_->name) for @nodes;
is($n1->safe_psql('postgres', q{SELECT count(*) FROM pg_cursors}), 0, 'G: no cursor is left on node 1');
is($_->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%'}), '0', 'G: no helper transaction is left open on ' . $_->name) for @nodes;

done_testing();
