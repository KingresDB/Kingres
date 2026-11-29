# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/361_write_from_faults.pl
#
# UPDATE ... FROM and DELETE ... USING of a distributed table (write_from.c): faults, cancels, moves and concurrent writers.  The rule in
# sections A to D: a statement either changes the rows of the single statement, each in the group that owns its bucket, or fails (KS001
# when the map changed) and changes nothing: no row in any group, no prepared transaction.  The fault points are wj_before_first_group,
# wj_between_groups and wj_before_commit of fanout.c (the read side is read at wj_before_collect), fanout_after_run and the commit points
# of 2a.
#
#   A. an error at every point, for the colocated shape and for the shape with a read side that is sent
#   B. a cancel at every wait
#   C. a group that dies in the middle; the origin that dies after the prepare and after its own commit; the recovery
#   D. a bucket that moves between the plan and the run, after the first group ran, after every group ran; a prepared statement planned
#      before a move
#   E. concurrent writers (the isolation each path gives): READ COMMITTED waits for the row lock and applies the statement to the new
#      version of the row, REPEATABLE READ fails with a serialization error, writers on overlapping rows lose no update

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time sleep);
use KingresShardTest qw(make_cluster run_sql prepared_count wait_for_fault_file start_psql finish_psql release_node);

my $tmp = $PostgreSQL::Test::Utils::tmp_check;
my $ROWS = 240;
# W1: dst and src are colocated and joined on their keys; W2: the read side is a local table of the origin
my $W1 = q{UPDATE public.dst SET n = src.n FROM public.src WHERE dst.id = src.id};
my $W2 = q{UPDATE public.dst SET n = loc.z FROM public.loc WHERE dst.id = loc.x};
my $KS = qr/KS001|bucket map|map changed|no longer what it was|failed while a distributed statement|already uses node/;

sub setup3
{
	my ($prefix, %opt) = @_;
	my @n = make_cluster($prefix, 3, %opt);
	$n[0]->safe_psql('postgres', qq{
		CREATE TABLE public.src (id int PRIMARY KEY, n int);
		SELECT kingres.create_distributed_table('public.src', 'id', bucket_count => 12);
		CREATE TABLE public.dst (id int PRIMARY KEY, n int);
		SELECT kingres.create_distributed_table('public.dst', 'id', colocate_with => 'public.src');
		INSERT INTO public.src SELECT g, 1 FROM generate_series(1, $ROWS) g;
		INSERT INTO public.dst SELECT g, 0 FROM generate_series(1, $ROWS) g;
		CREATE TABLE public.loc (x int, z int);
		INSERT INTO public.loc SELECT g, 1 FROM generate_series(1, $ROWS) g;
	});
	$n[0]->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
	return @n;
}

sub plan_of
{
	my ($node, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, "EXPLAIN (COSTS OFF) $sql");
	return $rc == 0 ? $out : "ERROR: $err";
}

my $SRC_COLOC = q{(SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.src'::regclass)};

# every row of dst has n = $value (the statement ran on every group or on none), none twice, and nothing is prepared
sub clean_state
{
	my ($nodes, $value, $label) = @_;
	my $n1 = $nodes->[0];
	is($n1->safe_psql('postgres', "SELECT count(*) FROM public.dst"), $ROWS, "$label: dst holds $ROWS rows");
	is($n1->safe_psql('postgres', "SELECT count(*) FROM public.dst WHERE n = $value"), $ROWS, "$label: every row has n = $value");
	my $all = 0;
	for my $nd (@$nodes)
	{
		$all += $nd->safe_psql('postgres', "SET kingres_shard.enable_routing = off; SELECT count(*) FROM public.dst");
	}
	is($all, $ROWS, "$label: and each row is in one group only");
	is(prepared_count($_), 0, "$label: nothing is prepared on " . $_->name) for @$nodes;
}

# some node of the list has a lock request that is not granted (the writer waits for a row lock somewhere)
sub wait_any_waiter
{
	my ($timeout, @nodes) = @_;
	for (1 .. $timeout * 10)
	{
		for my $nd (@nodes)
		{
			return 1 if $nd->safe_psql(q{postgres}, q{SELECT count(*) FROM pg_locks WHERE NOT granted}) > 0;
		}
		sleep(0.1);
	}
	return 0;
}

sub bucket_of
{
	my ($node, $group) = @_;
	return $node->safe_psql('postgres', "SELECT min(bucket) FROM kingres.bucket_map WHERE colocation_id = $SRC_COLOC AND group_id = $group");
}

sub with_gate
{
	my ($n1, $point, $stmt, $during, $tag, $pre, $mode) = @_;
	$mode //= 'wait';
	my $gate = "$tmp/gate_wf_$tag";
	append_to_file($gate, 'x');
	my $sess = start_psql($n1, ($pre // '') . " SET kingres_shard.fault_injection = '$point:$mode:$gate'; $stmt");
	ok(wait_for_fault_file("$gate.reached", 60), "the statement waits at $point ($tag)");
	$during->();
	unlink $gate;
	return finish_psql($sess);
}

my @nodes = setup3('wff');
my ($n1, $n2, $n3) = @nodes;
like(plan_of($n1, $W1), qr/Pushed: colocated UPDATE/, 'the colocated statement of the tests is shipped whole');
like(plan_of($n1, $W2), qr/Pushed: UPDATE ... FROM \/ DELETE ... USING with a read side routed/, 'the statement with a read side is shipped with it');
my $reset = sub { $n1->safe_psql('postgres', 'UPDATE public.dst SET n = 0') };

# ---------------------------------------------------------------------------
# A. an error at every point
# ---------------------------------------------------------------------------
my @points = qw(wj_before_first_group wj_between_groups wj_before_commit fanout_after_run before_prepare after_first_prepare after_prepare after_log);
for my $shape (['colocated', $W1], ['sent', $W2])
{
	my ($sname, $stmt) = @$shape;
	for my $variant ('', ' RETURNING dst.id')
	{
		for my $point (@points, ($sname eq 'sent' ? ('wj_before_collect') : ()))
		{
			my ($rc, $out, $err) = run_sql($n1, "SET kingres_shard.fault_injection = '$point:error'; $stmt$variant");
			isnt($rc, 0, "$sname: an error at $point fails the statement$variant");
			like($err, qr/injected failure at \Q$point\E/, '... with that error (the point was reached)');
			clean_state(\@nodes, 0, "$sname: after an error at $point$variant");
			my ($rc2, $o2, $e2) = run_sql($n1, "$stmt$variant");
			is($rc2, 0, "$sname: the next statement works after $point") or diag($e2);
			clean_state(\@nodes, 1, "$sname: after the next statement ($point)");
			$reset->();
		}
	}
}

# ---------------------------------------------------------------------------
# B. a cancel at every wait
# ---------------------------------------------------------------------------
{
	my $n = 0;
	for my $shape (['colocated', $W1], ['sent', $W2])
	{
		my ($sname, $stmt) = @$shape;
		for my $point (qw(wj_before_first_group wj_between_groups wj_before_commit))
		{
			my $gate = "$tmp/gate_wfb_" . $n++;
			append_to_file($gate, 'x');
			my $sess = start_psql($n1, "SET kingres_shard.fault_injection = '$point:wait:$gate';
				DO \$\$ BEGIN
				  BEGIN $stmt; EXCEPTION WHEN query_canceled THEN RAISE NOTICE 'cancelled at $point'; END;
				  $stmt;
				END \$\$");
			ok(wait_for_fault_file("$gate.reached", 30), "$sname: the statement waits at $point");
			my $pid = $n1->safe_psql('postgres',
				"SELECT pid FROM pg_stat_activity WHERE query LIKE '%$point:wait:$gate%' AND pid <> pg_backend_pid()");
			$n1->safe_psql('postgres', "SELECT pg_cancel_backend($pid)");
			unlink $gate;
			my ($out, $err) = finish_psql($sess);
			like($err, qr/cancelled at \Q$point\E/, "$sname: a cancel at $point is caught by the block");
			unlike($err, qr/ERROR/, '... and the transaction goes on without an error');
			clean_state(\@nodes, 1, "$sname: after a cancel at $point and the next statement");
			$reset->();
		}
	}
}

# ---------------------------------------------------------------------------
# C. a group that dies; the origin that dies
# ---------------------------------------------------------------------------
for my $shape (['colocated', $W1], ['sent', $W2])
{
	my ($sname, $stmt) = @$shape;
	my ($out, $err) = with_gate($n1, 'wj_between_groups', $stmt, sub { $n3->stop('immediate') }, "die_$sname");
	isnt($err, '', "$sname: a group that died fails the statement");
	like($err, qr/connect|connection|lost|terminat|FATAL|server closed|failed/i, '... with a connection error');
	$n3->start;
	$n3->poll_query_until('postgres', 'SELECT true');
	clean_state(\@nodes, 0, "$sname: after a group died in the middle of the statement");
}
sub crash_origin
{
	my ($stmt, $point) = @_;
	my ($rc, $out, $err) = run_sql($n1, "SET kingres_shard.fault_injection = '$point:kill'; $stmt");
	isnt($rc, 0, "the origin dies at $point");
	$n1->stop('immediate', fail_ok => 1);
	$n1->start;
}
{
	crash_origin($W1, 'after_prepare');
	cmp_ok(prepared_count($n2) + prepared_count($n3), '>=', 1, 'transactions are left prepared on the groups');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
	clean_state(\@nodes, 0, 'after recovery of a crash before the decision was logged (colocated)');
}
{
	crash_origin($W2, 'after_commit');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
	clean_state(\@nodes, 1, 'after recovery of a crash after the local commit (read side sent)');
}
release_node($_) for @nodes;

# ---------------------------------------------------------------------------
# D. a bucket moves
# ---------------------------------------------------------------------------
for my $shape (['colocated', $W1], ['sent', $W2])
{
	my ($sname, $stmt) = @$shape;
	{
		# 1. between the other two groups, after the plan and before the first group runs
		my @m = setup3("wd1$sname", logical => 1);
		my $m1 = $m[0];
		my $b = bucket_of($m1, 1);
		my ($out, $err) = with_gate($m1, 'wj_before_first_group', $stmt, sub { $m1->safe_psql('postgres', "SELECT kingres.move_bucket($SRC_COLOC, $b, 2)") }, "d1$sname");
		like($err, $KS, "$sname: a bucket that moved between the plan and the run fails the statement with the retryable error");
		clean_state(\@m, 0, "$sname: after the failed statement");
		my ($rc, $o2, $e2) = run_sql($m1, $stmt);
		is($rc, 0, "$sname: the statement repeated is planned with the new map and works") or diag($e2);
		clean_state(\@m, 1, "$sname: after the repeat");
		release_node($_) for @m;
	}
	{
		# 2. a bucket of the origin's own group moves away while the statement waits after its first group
		my @m = setup3("wd2$sname", logical => 1);
		my $m1 = $m[0];
		my $b = bucket_of($m1, 0);
		my $mover;
		my ($out, $err) = with_gate($m1, 'wj_between_groups', $stmt, sub {
				$mover = start_psql($m1, "SELECT kingres.move_bucket($SRC_COLOC, $b, 1)");
				sleep(4);
			}, "d2$sname");
		my ($mo, $me) = finish_psql($mover);
		unlike($me, qr/ERROR/, "$sname: the move completes") or diag($me);
		if ($err =~ /ERROR/)
		{
			like($err, $KS, "$sname: the statement failed with the retryable error");
			clean_state(\@m, 0, "$sname: after the failed statement and the move");
		}
		else
		{
			pass("$sname: the statement succeeded (the switch waited for it)");
			clean_state(\@m, 1, "$sname: after the statement and the move");
		}
		release_node($_) for @m;
	}
	{
		# 3. a bucket moves into a group that the statement has written, after every group ran
		my @m = setup3("wd3$sname", logical => 1);
		my $m1 = $m[0];
		my $b = bucket_of($m1, 2);
		my $mover;
		my ($out, $err) = with_gate($m1, 'wj_before_commit', $stmt, sub {
				$mover = start_psql($m1, "SELECT kingres.move_bucket($SRC_COLOC, $b, 1)");
				sleep(4);
			}, "d3$sname");
		my ($mo, $me) = finish_psql($mover);
		unlike($me, qr/ERROR/, "$sname: the move completes") or diag($me);
		if ($err =~ /ERROR/)
		{
			like($err, $KS, "$sname: the statement failed with the retryable error");
			clean_state(\@m, 0, "$sname: after the failed statement and the move");
		}
		else
		{
			pass("$sname: the statement succeeded");
			clean_state(\@m, 1, "$sname: after the statement and the move");
		}
		release_node($_) for @m;
	}
	{
		# 4. a prepared statement planned before a move, executed after it
		my @m = setup3("wd4$sname", logical => 1);
		my $m1 = $m[0];
		my $b = bucket_of($m1, 1);
		my $s = $m1->background_psql('postgres', on_error_stop => 0);
		$s->query_safe("PREPARE pw AS $stmt");
		$s->query_safe('EXECUTE pw') for (1 .. 6);
		$s->query_safe('UPDATE public.dst SET n = 0');
		$m1->safe_psql('postgres', "SELECT kingres.move_bucket($SRC_COLOC, $b, 2)");
		$s->query_safe('SET plan_cache_mode = force_generic_plan');
		$s->{stderr} = '';
		$s->query('EXECUTE pw');
		my $e = $s->{stderr};
		$s->{stderr} = '';
		if ($e =~ /ERROR/)
		{
			like($e, $KS, "$sname: the plan made before the move fails with the retryable error");
			$s->query('EXECUTE pw');
			is($s->{stderr}, '', "$sname: ... and works when repeated");
		}
		else
		{
			pass("$sname: the plan made before the move was right");
		}
		$s->quit;
		clean_state(\@m, 1, "$sname: a prepared statement planned before a move is planned again and works");
		release_node($_) for @m;
	}
}

# ---------------------------------------------------------------------------
# E. concurrent writers
# ---------------------------------------------------------------------------
{
	my @c = setup3('wfe');
	my ($c1, $c2, $c3) = @c;
	# the same sequence on a single node, to compare
	my $single = PostgreSQL::Test::Cluster->new('wfes');
	$single->init;
	$single->start;
	$single->safe_psql('postgres', qq{
		CREATE TABLE public.src (id int PRIMARY KEY, n int);
		CREATE TABLE public.dst (id int PRIMARY KEY, n int);
		CREATE TABLE public.loc (x int, z int);
		INSERT INTO public.src SELECT g, 1 FROM generate_series(1, $ROWS) g;
		INSERT INTO public.dst SELECT g, 0 FROM generate_series(1, $ROWS) g;
		INSERT INTO public.loc SELECT g, 1 FROM generate_series(1, $ROWS) g;
	});
	$_->safe_psql('postgres', "CREATE TABLE IF NOT EXISTS public.loc (x int, z int); TRUNCATE public.loc; INSERT INTO public.loc SELECT g, 1 FROM generate_series(1, $ROWS) g") for ($c2, $c3);
	my $state = sub { return $_[0]->safe_psql('postgres', q{SELECT string_agg(id || ':' || n, ',' ORDER BY id) FROM public.dst WHERE id <= 12}) };

	# E1/E2: READ COMMITTED: the second writer waits for the row lock, then applies its statement to the new version of the row
	for my $shape (['colocated', q{UPDATE public.dst SET n = dst.n + src.n FROM public.src WHERE dst.id = src.id AND dst.id <= 12}],
				   ['sent', q{UPDATE public.dst SET n = dst.n + loc.z FROM public.loc WHERE dst.id = loc.x AND dst.id <= 12}])
	{
		my ($sname, $stmt) = @$shape;
		for my $run ('cluster', 'single')
		{
			my ($holder_node, $writer_node) = $run eq 'cluster' ? ($c1, $c2) : ($single, $single);
			$holder_node->safe_psql('postgres', 'UPDATE public.dst SET n = 0');
			my $holder = $holder_node->background_psql('postgres', on_error_stop => 0);
			$holder->query_safe('BEGIN');
			$holder->query_safe('UPDATE public.dst SET n = n + 100 WHERE id = 5');
			my $w = start_psql($writer_node, $stmt);
			ok(wait_any_waiter(60, $c1, $c2, $c3, $single), "$sname ($run): the writer waits for the row lock");
			$holder->query_safe('COMMIT');
			my ($o, $e) = finish_psql($w);
			is($e, '', "$sname ($run): the writer finishes without an error");
			$holder->quit;
		}
		is($state->($c3), $state->($single), "$sname: READ COMMITTED gives the single node's result (the statement applies to the new version of the row: row 5 is 101)");
		like($state->($c3), qr/(^|,)5:101(,|$)/, "$sname: the row that was updated meanwhile got the statement on top of the other update");
	}

	# E3: REPEATABLE READ: the group fails the statement when the row it would change was changed after the snapshot
	for my $shape (['colocated', q{UPDATE public.dst SET n = src.n FROM public.src WHERE dst.id = src.id AND dst.id = 5}],
				   ['sent', q{UPDATE public.dst SET n = loc.z FROM public.loc WHERE dst.id = loc.x AND dst.id = 5}])
	{
		my ($sname, $stmt) = @$shape;
		my %res;
		for my $run ('cluster', 'single')
		{
			my ($a, $b) = $run eq 'cluster' ? ($c1, $c2) : ($single, $single);
			$a->safe_psql('postgres', 'UPDATE public.dst SET n = 0');
			my $s = $b->background_psql('postgres', on_error_stop => 0);
			$s->query_safe('BEGIN ISOLATION LEVEL REPEATABLE READ');
			$s->query_safe('SELECT count(*) FROM public.dst');
			$a->safe_psql('postgres', 'UPDATE public.dst SET n = 55 WHERE id = 5');
			$s->{stderr} = '';
			$s->query($stmt);
			$res{$run} = $s->{stderr};
			$s->query('ROLLBACK');
			$s->quit;
		}
		like($res{single}, qr/could not serialize access due to concurrent update/, "$sname: the single node fails the statement under REPEATABLE READ");
		like($res{cluster}, qr/could not serialize access due to concurrent update/, "$sname: so does the cluster (the error of the group is the client's)");
	}

	# E4: writers on overlapping rows from three nodes lose no update, and nobody deadlocks
	{
		$c1->safe_psql('postgres', 'UPDATE public.dst SET n = 0');
		my @s;
		for my $nd ($c1, $c2, $c3)
		{
			push @s, start_psql($nd, join("\n", map { q{UPDATE public.dst SET n = dst.n + loc.z FROM public.loc WHERE dst.id = loc.x;} } (1 .. 6)));
		}
		my $errs = '';
		for my $p (@s) { my ($o, $e) = finish_psql($p); $errs .= $e; }
		is($errs, '', 'three nodes run six statements each over the same rows without an error');
		is($c1->safe_psql('postgres', 'SELECT count(*) FILTER (WHERE n = 18) || \'/\' || count(*) FROM public.dst'), "$ROWS/$ROWS",
			'every row got all 18 increments: no update is lost');
		is(prepared_count($_), 0, 'nothing is prepared on ' . $_->name) for @c;
	}
	$single->stop;
	release_node($_) for @c;
}

done_testing();
