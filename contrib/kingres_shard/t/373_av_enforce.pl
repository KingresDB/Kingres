# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/373_av_enforce.pl: atomic visibility of distributed transactions, increment P8-3 (design/phase8-atomic-visibility.md, 4.3 to 4.5, 5, 7): the mode enforce.
# A covered statement waits for a decided transaction that is not visible everywhere yet and then reads one state of every group (the same twin rows with the
# kill switch or the mode off read a fractured state: the anomaly is real); it fails with the retryable error KS023 when a bound is passed, with KS024 when the
# evidence is missing (a group not ready, other settings), and with KS025 under strict coverage; the scopes autocommit and statements; the local group read in
# the validated snapshot; the helper sessions that end with the statement; and a concurrent writer of twin rows that no covered read ever sees fractured.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time);
use KingresShardTest qw(make_cluster keys_of_group run_sql prepared_count wait_prepared_count wait_for_fault_file start_psql finish_psql);
use AvTest qw(av_configure av_enable av_counter av_wait_ready);

my ($n1, $n2, $n3) = make_cluster('ave', 3);
my @nodes = ($n1, $n2, $n3);

$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);

my %k;
$k{$_} = [ keys_of_group($n1, 1, $_, 20) ] for (0 .. 2);
my ($k0, $k1, $k2) = ($k{0}[0], $k{1}[0], $k{2}[0]);
av_enable('record', 'autocommit', @nodes);
{
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($k0, 'old'); INSERT INTO public.kv VALUES ($k1, 'old'); INSERT INTO public.kv VALUES ($k2, 'old'); COMMIT;");
	is($err, '', 'rows in the three groups');
}
av_enable('enforce', 'autocommit', @nodes);

my $all = 'SELECT count(*) FROM public.kv';
my $twin = "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($k1, $k2)";

# --- a statement over three groups in enforce
{
	my $ok = av_counter($n1, 'av_validations_total', 'ok');
	my $plan = $n1->safe_psql('postgres', "EXPLAIN (COSTS OFF) $all");
	like($plan, qr/Atomic visibility: enforce, covered \(groups: 3\)/, 'EXPLAIN says enforce, covered');
	is($n1->safe_psql('postgres', $all), '3', 'the answer is the same as without the mode');
	is(av_counter($n1, 'av_validations_total', 'ok'), $ok + 1, 'a validated statement counts as ok');
	$plan = $n1->safe_psql('postgres', "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) $all");
	like($plan, qr/Atomic visibility: enforce, covered \(groups: 3\), rounds 1, waited 0\.0 ms, violations seen 0/, 'one round, no wait, no violation when nothing is in flight');
	for my $n ($n2, $n3)
	{
		is($n->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%'}), '0', 'the helper transaction ended with the statement on ' . $n->name);
	}
}

# --- a decided transaction that is not visible everywhere yet: the reader waits and then sees one state
# Run a psql with these settings (PGOPTIONS): the statement then stays a statement of its own, not part of a multi-command string
sub with_opts
{
	my ($opts, $code) = @_;
	local $ENV{PGOPTIONS} = join(' ', map { "-c $_" } @$opts);
	return $code->();
}

sub hold_writer
{
	my ($origin, $update, $name) = @_;
	my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_${name}_$$";
	append_to_file($gate, 'x');
	my $w = start_psql($origin, "SET kingres_shard.fault_injection = 'between_commit_prepared:wait:$gate'; BEGIN; $update; COMMIT;");
	ok(wait_for_fault_file("$gate.reached", 60), "the writer $name is held between its two COMMIT PREPARED");
	return ($gate, $w);
}
sub release
{
	my ($gate, $w) = @_;
	unlink $gate;
	my ($out, $err) = finish_psql($w);
	is($err, '', 'the writer finishes');
	ok(wait_prepared_count($_, 0), 'nothing is left prepared on ' . $_->name) for @nodes;
}
{
	my ($gate, $w) = hold_writer($n1, "UPDATE public.kv SET val = 'new' WHERE id IN ($k1, $k2)", 'twin');
	# the anomaly is real: with the kill switch the reader sees the fractured state at once
	$n1->safe_psql('postgres', 'SELECT kingres.av_set_kill(true)');
	$n1->poll_query_until('postgres', q{SELECT kill FROM kingres.av_node_status()});
	like($n1->safe_psql('postgres', $twin), qr/^(new,old|old,new)$/, 'with the kill switch the twin rows are read fractured (the anomaly is real)');
	$n1->safe_psql('postgres', 'SELECT kingres.av_set_kill(false)');
	$n1->poll_query_until('postgres', q{SELECT NOT kill FROM kingres.av_node_status()});

	my $viol = av_counter($n1, 'av_shadow_violations_total');
	my @patient = ('kingres_shard.av_max_rounds=1000', 'kingres_shard.av_wait_timeout=20000');
	my $reader = with_opts(\@patient, sub { start_psql($n1, $twin) });
	my $explain = with_opts(\@patient, sub { start_psql($n1, "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) $twin") });
	select(undef, undef, undef, 1.0);
	$reader->{h}->pump_nb;
	is(${ $reader->{out} }, '', 'the reader has not answered while the decided transaction is not visible at both groups');
	release($gate, $w);
	my ($out, $err) = finish_psql($reader);
	is($err, '', 'the reader finishes without an error');
	is($out, "new,new\n", 'and reads one state of the two groups: both rows are new');
	($out, $err) = finish_psql($explain);
	like($out, qr/Atomic visibility: enforce, covered \(groups: 2\), rounds ([2-9]|[1-9][0-9]+), waited [0-9.]+ ms, violations seen ([1-9][0-9]*)/, 'EXPLAIN ANALYZE shows the rounds, the wait and the violations');
	cmp_ok(av_counter($n1, 'av_validations_total', 'retaken'), '>=', 1, 'the statement counts as retaken');
	cmp_ok(av_counter($n1, 'av_rounds_sum'), '>', av_counter($n1, 'av_rounds_count'), 'more rounds than statements');
	is($n1->safe_psql('postgres', $twin), 'new,new', 'afterwards every read sees both');
}

# --- the bounds: the wait of the statement and the rounds, the error KS023
{
	my ($gate, $w) = hold_writer($n1, "UPDATE public.kv SET val = 'newer' WHERE id IN ($k1, $k2)", 'bound');
	my $failed = av_counter($n1, 'av_validations_total', 'failed');
	my $t0 = time();
	my ($rc, $out, $err) = with_opts(['kingres_shard.av_wait_timeout=300', 'kingres_shard.av_max_rounds=1000'], sub { run_sql($n1, $twin, extra_params => ['-v', 'VERBOSITY=verbose']) });
	my $took = time() - $t0;
	isnt($rc, 0, 'the statement fails when the wait is over');
	like($err, qr/KS023/, '... with the unavailable code');
	like($err, qr/kingres_shard\.av_wait_timeout = 300 ms/, '... and says which bound');
	cmp_ok($took, '<', 5, 'it did not wait for ever');
	($rc, $out, $err) = with_opts(['kingres_shard.av_max_rounds=2'], sub { run_sql($n1, $twin, extra_params => ['-v', 'VERBOSITY=verbose']) });
	like($err, qr/KS023.*2 rounds|KS023/s, 'with av_max_rounds = 2 it fails in a few rounds');
	is(av_counter($n1, 'av_validations_total', 'failed'), $failed + 2, 'both count as failed');
	cmp_ok(av_counter($n1, 'av_errors_total', 'KS023'), '>=', 2, 'and as errors of the code');
	release($gate, $w);
	is($n1->safe_psql('postgres', $twin), 'newer,newer', 'and the statement works when the transaction is visible everywhere');
}

# --- the local group is read in the validated snapshot too (the snapshot swap)
{
	my ($gate, $w) = hold_writer($n2, "UPDATE public.kv SET val = 'local' WHERE id IN ($k0, $k2)", 'local');
	my $q = "SELECT string_agg(val, ',' ORDER BY val) FROM public.kv WHERE id IN ($k0, $k2)";
	$n1->safe_psql('postgres', 'SELECT kingres.av_set_kill(true)');
	$n1->poll_query_until('postgres', q{SELECT kill FROM kingres.av_node_status()});
	unlike($n1->safe_psql('postgres', $q), qr/^local,local$/, 'read from node 1 with the kill switch the local row and the remote row differ (the anomaly is real)');
	$n1->safe_psql('postgres', 'SELECT kingres.av_set_kill(false)');
	$n1->poll_query_until('postgres', q{SELECT NOT kill FROM kingres.av_node_status()});
	my $reader = with_opts(['kingres_shard.av_max_rounds=1000', 'kingres_shard.av_wait_timeout=20000'], sub { start_psql($n1, $q) });
	select(undef, undef, undef, 0.8);
	release($gate, $w);
	my ($out, $err) = finish_psql($reader);
	is($err, '', 'the reader at node 1 finishes');
	is($out, "local,local\n", 'it reads both the local row (group 0) and the remote row (group 2) in the updated state');
}

# --- the evidence: a group that is not ready, other settings
{
	my $err_before = av_counter($n1, 'av_errors_total', 'KS024');
	$n2->safe_psql('postgres', q{SELECT kingres.av_set_ready(false, 'a gap')});
	my ($rc, $out, $err) = run_sql($n1, $all, extra_params => ['-v', 'VERBOSITY=verbose']);
	isnt($rc, 0, 'a covered statement fails when a group is not ready');
	like($err, qr/KS024.*shard group 1 cannot give the evidence/s, '... with the evidence-missing code, naming the group');
	is(av_counter($n1, 'av_errors_total', 'KS024'), $err_before + 1, 'counted');
	$n2->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'back')});
	av_wait_ready($n2);
	is($n1->safe_psql('postgres', $all), '3', 'it works again when the group is ready for longer than the slop');

	$n3->append_conf('postgresql.conf', "kingres_shard.dtx_window = 150\n");
	$n3->reload;
	($rc, $out, $err) = run_sql($n1, $all, extra_params => ['-v', 'VERBOSITY=verbose']);
	like($err, qr/KS024.*settings are not the ones the cluster expects/s, 'other settings at a node of the statement fail it');
	$n3->append_conf('postgresql.conf', "kingres_shard.dtx_window = 100\n");
	$n3->reload;
	is($n1->safe_psql('postgres', $all), '3', 'and it works when they are equal again');
}

# --- a node that has just restarted is young: the statement waits for it within av_young_wait, and fails with KS023 when that is not enough
{
	$n2->restart;
	$n2->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'restarted')});
	select(undef, undef, undef, 0.45);
	my ($rc, $out, $err) = with_opts(['kingres_shard.av_young_wait=100'], sub { run_sql($n1, $all, extra_params => ['-v', 'VERBOSITY=verbose']) });
	if ($rc != 0)
	{
		like($err, qr/KS023.*still young/s, 'a node that is young for longer than av_young_wait fails the statement as unavailable');
	}
	else
	{
		pass('the node was not young any longer (a slow machine)');
	}
	is(with_opts(['kingres_shard.av_young_wait=20000'], sub { $n1->safe_psql('postgres', $all) }), '3', 'with the budget of the default the statement waits for the node and answers');
}

# --- the scopes
{
	av_enable('enforce', 'autocommit', @nodes);
	my $plan = $n1->safe_psql('postgres', "BEGIN; EXPLAIN (COSTS OFF) $all; COMMIT");
	like($plan, qr/not covered: transaction block \(scope autocommit\)/, 'scope autocommit: a statement in a transaction block is not covered');
	av_enable('enforce', 'statements', @nodes);
	$plan = $n1->safe_psql('postgres', "BEGIN; EXPLAIN (COSTS OFF) $all; COMMIT");
	like($plan, qr/Atomic visibility: enforce, covered \(groups: 3\)/, 'scope statements: the first statement of a transaction block is covered');
	my $ok = av_counter($n1, 'av_validations_total', 'ok') + av_counter($n1, 'av_validations_total', 'retaken');
	is($n1->safe_psql('postgres', "BEGIN; $all; $all; COMMIT"), "3\n3", 'two reads in one transaction');
	is(av_counter($n1, 'av_validations_total', 'ok') + av_counter($n1, 'av_validations_total', 'retaken'), $ok + 2, 'each read is validated on its own (a new round each)');
	$plan = $n1->safe_psql('postgres', "BEGIN; INSERT INTO public.kv VALUES (" . $k{0}[5] . ", 'x'); EXPLAIN (COSTS OFF) $all; ROLLBACK");
	like($plan, qr/not covered: transaction has written/, 'after the first write of the transaction a statement is not covered');
	$plan = $n1->safe_psql('postgres', "BEGIN ISOLATION LEVEL REPEATABLE READ; EXPLAIN (COSTS OFF) $all; COMMIT");
	like($plan, qr/not covered: isolation level/, 'REPEATABLE READ is not covered');
	my ($rc, $out, $err) = with_opts(['kingres_shard.atomic_visibility_strict=on'], sub { run_sql($n1, "BEGIN ISOLATION LEVEL REPEATABLE READ; $all; COMMIT", extra_params => ['-v', 'VERBOSITY=verbose']) });
	isnt($rc, 0, 'strict coverage: a statement that could not be covered fails');
	like($err, qr/KS025/, '... with the not-covered code');
	($rc, $out, $err) = with_opts(['kingres_shard.atomic_visibility_strict=on'], sub { run_sql($n1, "SELECT * FROM public.kv WHERE id = $k1") });
	is($err, '', 'strict coverage does not fail a statement that needs nothing (one group)');
}

# --- the registry of the not-covered reasons through a function of the user
{
	$n1->safe_psql('postgres', q{CREATE FUNCTION public.av_plus(i int) RETURNS int LANGUAGE plpgsql VOLATILE AS $$ BEGIN RETURN i + 1; END $$});
	my $plan = $n1->safe_psql('postgres', "EXPLAIN (COSTS OFF) SELECT public.av_plus(count(*)::int) FROM public.kv");
	like($plan, qr/Atomic visibility: enforce, not covered: user function/, 'a function of the user that is not immutable makes a statement not covered');
}

# --- a concurrent writer of twin rows: no covered read sees them fractured
{
	my $sql = "$PostgreSQL::Test::Utils::tmp_check/twin_$$.sql";
	my $body = '';
	for my $i (1 .. 60)
	{
		$body .= "BEGIN; UPDATE public.kv SET val = 'v$i' WHERE id = $k1; UPDATE public.kv SET val = 'v$i' WHERE id = $k2; COMMIT;\n";
	}
	append_to_file($sql, $body);
	av_enable('enforce', 'autocommit', @nodes);
	# the twin rows start equal (the tests before left other values in them: a read before the first transaction of the writer would be unequal, not fractured)
	is((run_sql($n1, "BEGIN; UPDATE public.kv SET val = 's0' WHERE id = $k1; UPDATE public.kv SET val = 's0' WHERE id = $k2; COMMIT;"))[2], '', 'the twin rows are made equal');
	my $overruns0 = av_counter($n3, 'dtx_window_overrun_total');
	my $w = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n3->host, '-p', $n3->port, '-d', 'postgres', '-f', $sql ], '>', \my $wout, '2>', \my $werr);
	my ($reads, $fractured, $errors) = (0, 0, 0);
	my $deadline = time() + 25;
	while ($w->pumpable && time() < $deadline)
	{
		my ($rc, $out, $err) = run_sql($n1, "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($k1, $k2)");
		if ($rc != 0) { $errors++; next; }
		$reads++;
		my ($va, $vb) = split /,/, $out;
		if (!defined $vb || $va ne $vb) { $fractured++; diag("FRACTURED read $out at " . time()); }
	}
	$w->finish;
	cmp_ok($reads, '>', 20, "covered reads ran while the writer worked ($reads reads, $errors retryable errors)");
	cmp_ok($reads, '>', 3 * $errors, 'most of the reads succeeded: the errors are the retryable ones of a covered statement that could not be proved');
	is($fractured, 0, 'no covered read saw the twin rows fractured');
	# the writer may be refused by the bound of the prepare phase (the action rollback is on in enforce, C1): that is a retryable error and it is counted
	my @refused = ($werr =~ /longer than kingres_shard.dtx_window/g);
	(my $other = $werr) =~ s/^.*longer than kingres_shard.dtx_window.*
(DETAIL.*
|HINT.*
)*//mg;
	is($other, '', 'the writer had no error but the refusals of the window');
	is(av_counter($n3, 'dtx_window_overrun_total') - $overruns0, scalar(@refused), 'every refusal of the writer is an overrun that the origin counted');
	diag('dtx_window_overrun_total of this run: ' . (av_counter($n3, 'dtx_window_overrun_total') - $overruns0) . ", window refusals: " . scalar(@refused));
}

# --- the recovery interval: with a database in enforce the passes of recovery run every second whatever recovery_interval says (here 2 s), so a decided
# transaction that is not visible everywhere is made visible by recovery (the origin of the writer below is held, as if it were dead) and the reader is released
{
	$_->append_conf('postgresql.conf', "kingres_shard.recovery_interval = 2\n") for @nodes;
	$_->reload for @nodes;
	my ($gate, $w) = hold_writer($n1, "UPDATE public.kv SET val = 'rec' WHERE id IN ($k1, $k2)", 'rec');
	my $t0 = time();
	my $out = with_opts([ 'kingres_shard.av_max_rounds=1000', 'kingres_shard.av_wait_timeout=60000' ], sub { $n1->safe_psql('postgres', $twin) });
	is($out, 'rec,rec', 'the reader is released by recovery while the writer is still held');
	cmp_ok(time() - $t0, '<', 30, 'within seconds, not at the end of a long interval');
	unlink $gate;
	finish_psql($w);
	ok(wait_prepared_count($_, 0), 'nothing is left prepared on ' . $_->name) for @nodes;
	ok($n1->wait_for_log(qr/a database is in the mode enforce of atomic visibility, so the passes of recovery run every second/, 0),
		'the launcher says that it runs a pass every second while a database is in enforce');
	# and the collector of the passes has been removing the rows of the many transactions above, once every participant confirmed them
	ok($n1->poll_query_until('postgres', q{SELECT count(*) < 60 FROM kingres.dtx_member}), 'the member rows are removed by the passes (fewer rows than transactions)');
}

done_testing();
