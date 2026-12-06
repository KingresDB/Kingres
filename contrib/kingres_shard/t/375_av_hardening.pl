# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/375_av_hardening.pl: atomic visibility of distributed transactions, the findings of the independent review of the first extension side (design section 21):
#
#   C1  the bound of the prepare phase is enforced in the mode enforce whatever the window action says, a node that does not say rollback fails a covered statement, and
#       the mode enforce is refused on a node that does not say it
#   H1  a stall of the origin between its last check and the moment its commit is visible: it waits av_slop before COMMIT PREPARED when it took longer than dtx_window, so a
#       round of a reader that straddles the commit is longer than the slop and is refused (a reader held between the snapshots of two groups, with fault points)
#       and the seed bound of the origin's own row is the whole window (the rule as a function on reports)
#   M1  a wait for a young node is not a round; M2 a restart after a crash is a start of the instance; M3 the validation is not quadratic and a report has a size cap;
#   M4  the coordinator's own settings; M5 who may write a member row; L2 only the prepared transactions of this database.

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

my ($n1, $n2, $n3) = make_cluster('avh', 3);
my @nodes = ($n1, $n2, $n3);

$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);
# a wider window than the other tests: Wt = 2 * (300 + 200) = 1000 ms, so Wt / 2 = 500 ms and a stall of 700 ms is beyond every seed bound
for my $n (@nodes)
{
	$n->append_conf('postgresql.conf', "kingres_shard.dtx_window = 300\nrestart_after_crash = on\n");
	$n->reload;
}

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
# the validation as a function of reports is a test function: not in the script of the extension, made here by the superuser from the library
for my $n (@nodes)
{
	$n->safe_psql('postgres', q{CREATE FUNCTION kingres.internal_av_validate(p_reports jsonb, p_wt_us bigint) RETURNS text AS '$libdir/kingres_shard', 'kingres_internal_av_validate' LANGUAGE C STRICT});
}
sub with_opts
{
	my ($opts, $code) = @_;
	local $ENV{PGOPTIONS} = join(' ', map { "-c $_" } @$opts);
	return $code->();
}
# the window of every node (the same everywhere: it is in the settings hash), and the cluster made ready again
sub set_window
{
	my ($ms) = @_;
	for my $n (@nodes)
	{
		$n->append_conf('postgresql.conf', "kingres_shard.dtx_window = $ms
");
		$n->reload;
		$n->poll_query_until('postgres', "SELECT dtx_window_ms = $ms FROM kingres.av_node_status()");
	}
	av_enable('enforce', 'autocommit', @nodes);
}

sub gate_file
{
	my ($name) = @_;
	my $g = "$PostgreSQL::Test::Utils::tmp_check/gate_${name}_$$";
	append_to_file($g, 'x');
	return $g;
}
# a writer on $origin held at $point (a fault point of the commit) until the gate is removed
sub hold_at
{
	my ($origin, $point, $update, $name) = @_;
	my $gate = gate_file($name);
	my $w = start_psql($origin, "SET kingres_shard.fault_injection = '$point:wait:$gate'; BEGIN; $update; COMMIT;");
	ok(wait_for_fault_file("$gate.reached", 60), "the writer $name is held at $point");
	return ($gate, $w);
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# C1: the window is enforced in enforce, the action must be rollback everywhere
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	my $overruns = av_counter($n3, 'dtx_window_overrun_total');
	my ($gate, $w) = hold_at($n3, 'after_prepare', "UPDATE public.kv SET val = 'c1' WHERE id IN ($k1, $k2)", 'c1');
	select(undef, undef, undef, 0.7);
	is($n1->safe_psql('postgres', "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($k1, $k2)"), 'old,old',
		'while the origin is held after its PREPAREs the covered read sees the old state at both groups');
	unlink $gate;
	my ($out, $err) = finish_psql($w);
	like($err, qr/prepare phase of this distributed transaction took [0-9]+ ms, longer than kingres_shard.dtx_window \(300 ms\)/, 'the origin refuses the transaction whose prepare phase was too long');
	is(av_counter($n3, 'dtx_window_overrun_total'), $overruns + 1, 'and counts the overrun');
	ok(wait_prepared_count($_, 0), 'the prepared transactions are rolled back, on ' . $_->name) for @nodes;
	is($n1->safe_psql('postgres', "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($k1, $k2)"), 'old,old', 'and nothing of it is visible');
}
# the same with the settings of a cluster that says count everywhere: the mode enforce still bounds the writers, and the covered statement fails (b), and the
# mode enforce cannot be switched on by the function (c)
{
	for my $n (@nodes)
	{
		$n->append_conf('postgresql.conf', "kingres_shard.dtx_window_action = count\n");
		$n->reload;
	}
	for my $n (@nodes)
	{
		ok($n->poll_query_until('postgres', q{SELECT window_action = 'count' FROM kingres.av_node_status()}), 'the action is count on ' . $n->name);
	}
	my ($rc, $out, $err) = run_sql($n1, q{SELECT kingres.av_set_mode('enforce', 'autocommit')}, extra_params => ['-v', 'VERBOSITY=verbose']);
	like($err, qr/55000.*needs kingres_shard.dtx_window_action = rollback/s, '(c) av_set_mode(enforce) is refused while the action is count');
	$AvTest::catalog_version += 100;
	# the cluster state with the hash of the count settings: every check of the hash passes, so only the action says no
	for my $n (@nodes)
	{
		my $hash = $n->safe_psql('postgres', q{SELECT kingres.internal_av_settings_hash(true, 300, 200, 2000, 'count')});
		$n->safe_psql('postgres', "SELECT kingres.av_push_cluster(true, '$hash', $AvTest::catalog_version, 'count')");
	}
	($rc, $out, $err) = run_sql($n1, $all, extra_params => ['-v', 'VERBOSITY=verbose']);
	like($err, qr/KS024.*dtx_window_action of this node is not rollback/s, '(b) a covered statement fails when the coordinator says count');
	my $overruns = av_counter($n3, 'dtx_window_overrun_total');
	my ($gate, $w) = hold_at($n3, 'after_prepare', "UPDATE public.kv SET val = 'c1b' WHERE id IN ($k1, $k2)", 'c1b');
	select(undef, undef, undef, 0.7);
	unlink $gate;
	(my $o, $err) = finish_psql($w);
	like($err, qr/longer than kingres_shard.dtx_window/, '(a) with the action count the mode enforce still refuses the slow transaction');
	is(av_counter($n3, 'dtx_window_overrun_total'), $overruns + 1, 'and counts it');
	ok(wait_prepared_count($_, 0), 'nothing is left prepared on ' . $_->name) for @nodes;
	for my $n (@nodes)
	{
		$n->append_conf('postgresql.conf', "kingres_shard.dtx_window_action = rollback\n");
		$n->reload;
		ok($n->poll_query_until('postgres', q{SELECT window_action = 'rollback' FROM kingres.av_node_status()}), 'the action is rollback again on ' . $n->name);
	}
	av_enable('enforce', 'autocommit', @nodes);
}
# the rule as a function on reports: another group that says count is evidence missing
sub report
{
	my (%o) = @_;
	my %r = (group_id => 1, mono_now => 1000000, boot_id => 7, ready => 't', ready_now => 't', ready_age_ms => 5000, cluster_ready => 't', settings_hash => 'h', expected_hash => 'h',
		young => 'f', clock_anomaly => 'f', recording => 't', cand_ids => '{}', cand_parts => '{}', cand_ages => '{}', pend_ids => '{}', pend_parts => '{}', inc_ids => '{}',
		window_action => 'rollback', %o);
	return '{' . join(',', map { "\"$_\": \"$r{$_}\"" } sort keys %r) . '}';
}
sub validate
{
	my ($wt, @reports) = @_;
	my $json = '[' . join(',', @reports) . ']';
	return $n1->safe_psql('postgres', "SELECT kingres.internal_av_validate('$json'::jsonb, $wt)");
}
is(validate(1000000, report(group_id => 1), report(group_id => 2)), 'ok', 'two good reports validate');
like(validate(1000000, report(group_id => 1), report(group_id => 2, window_action => 'count')), qr/^evidence: its dtx_window_action is not rollback.*\(group 2\)$/,
	'(b) a group that says count is evidence missing');

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# H1: a stall of the origin after its last check: the participants commit av_slop after it, so a round that straddles the commit is refused
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	# the writer's origin is node 2 (group 1), its participant node 1 (group 0), which is the local group of the reader
	my $comm = av_counter($n2, 'dtx_commit_overrun_total');
	my ($gateW, $w) = hold_at($n2, 'after_log', "UPDATE public.kv SET val = 'h1' WHERE id IN ($k0, $k1)", 'h1w');
	select(undef, undef, undef, 0.7);	# the stall: longer than Wt / 2 = 500 ms, so the rows of the participant are older than a seed may be
	my $gateR = gate_file('h1r');
	my $q = "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($k0, $k1)";
	my $reader = with_opts([ 'kingres_shard.av_max_rounds=1000', 'kingres_shard.av_wait_timeout=20000', "kingres_shard.fault_injection=av_acquire_gap:wait:$gateR" ],
		sub { start_psql($n1, $q) });
	ok(wait_for_fault_file("$gateR.reached", 60), 'the reader took the snapshot of node 2 (the transaction is not committed there) and waits before the one of its own group');
	# the origin commits and sends its second phase; then the reader goes on and takes the snapshot of node 1
	my $t_rel = time();
	unlink $gateW;
	my ($wout, $werr) = finish_psql($w);
	cmp_ok(time() - $t_rel, '>=', 0.18, 'the origin waited the slop (200 ms) after its commit before it sent COMMIT PREPARED');
	is($werr, '', 'the writer finished: it committed and, after the slop, sent COMMIT PREPARED');
	ok(wait_prepared_count($_, 0), 'nothing is left prepared on ' . $_->name) for @nodes;
	unlink $gateR;
	my ($out, $err) = finish_psql($reader);
	is($err, '', 'the reader finishes');
	is($out, "h1,h1\n", 'it reads one state: the round that straddled the commit was longer than the slop and was refused (the retake sees the transaction everywhere)');
	cmp_ok(av_counter($n2, 'dtx_commit_overrun_total'), '>', $comm, 'the origin counted that it took longer than the window between its first PREPARE and its commit');
}
# the seed bound (the rule as a function on reports): a row at a participant whose origin group is in the statement and has no row of it is judged by the whole window
# (the exposed side: the participant shows the commit first); every other row by Wt / 2
{
	my $wt = 1000000;
	my @c = (cand_ids => '{kingres_h2_1_100_200_p1.2}', cand_parts => '{1.2}');
	is(validate($wt, report(group_id => 1, @c, cand_ages => '{700000}'), report(group_id => 2)), 'V:kingres_h2_1_100_200_p1.2@2',
		'a participant row (group 1) 700 ms old whose origin (group 2) is in the statement and has no row of it is a seed: a violation');
	is(validate($wt, report(group_id => 1, @c, cand_ages => '{700000}'), report(group_id => 2, @c, cand_ages => '{650000}')), 'ok',
		'the same when the origin has its row: nothing is missing');
	is(validate($wt, report(group_id => 1, @c, cand_ages => '{1200000}'), report(group_id => 2)), 'ok', 'older than the whole window it is not a seed');
	is(validate($wt, report(group_id => 1, cand_ids => '{kingres_h3_1_100_200_p1.2.3}', cand_parts => '{1.2.3}', cand_ages => '{700000}'), report(group_id => 2)), 'ok',
		'the same age with an origin (group 3) that is not in the statement is not a seed');
	is(validate($wt, report(group_id => 1, cand_ids => '{kingres_h3_1_100_200_p1.2.3}', cand_parts => '{1.2.3}', cand_ages => '{400000}'), report(group_id => 2)),
		'V:kingres_h3_1_100_200_p1.2.3@2', 'within Wt / 2 a participant row is a seed');
	is(validate($wt, report(group_id => 2, cand_ids => '{kingres_h2_1_100_200_p1.2}', cand_parts => '{1.2}', cand_ages => '{700000}'), report(group_id => 1)), 'ok',
		'the row of the origin itself (the youngest of its transaction, never the first to show a commit) keeps the bound Wt / 2');
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# M-A: recovery does not undo the wait of the origin: with a slop of 800 ms the origin waits 800 ms after its commit, and a recovery pass during that time leaves the
# participant prepared (its first sighting of the decision starts its own wait); a reader that straddles the commit is refused
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
sub set_slop
{
	my ($ms) = @_;
	for my $n (@nodes)
	{
		$n->append_conf('postgresql.conf', "kingres_shard.av_slop = $ms\n");
		$n->reload;
		$n->poll_query_until('postgres', "SELECT av_slop_ms = $ms FROM kingres.av_node_status()");
	}
	av_enable('enforce', 'autocommit', @nodes);
	select(undef, undef, undef, $ms / 1000 + 0.2);
	av_wait_ready(@nodes);
}
{
	set_slop(800);		# Wt = 2 * (300 + 800) = 2200 ms, Wt / 2 = 1100 ms
	my $before = $n2->safe_psql('postgres', q{SELECT count(*) FROM kingres.dtx_log});
	my ($gateW, $w) = hold_at($n2, 'after_log', "UPDATE public.kv SET val = 'ma' WHERE id IN ($k0, $k1)", 'maw');
	select(undef, undef, undef, 1.3);	# a stall longer than Wt / 2
	my $gateR = gate_file('mar');
	my $q = "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($k0, $k1)";
	my $reader = with_opts([ 'kingres_shard.av_max_rounds=1000', 'kingres_shard.av_wait_timeout=30000', "kingres_shard.fault_injection=av_acquire_gap:wait:$gateR" ],
		sub { start_psql($n1, $q) });
	ok(wait_for_fault_file("$gateR.reached", 60), 'the reader holds the snapshot of the origin (not committed there)');
	my $t_rel = time();
	unlink $gateW;
	ok($n2->poll_query_until('postgres', "SELECT count(*) > $before FROM kingres.dtx_log"), 'the decision of the origin is committed (its row is visible)');
	$_->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()') for @nodes;
	is(prepared_count($n1), '1', 'a recovery pass during the wait of the origin leaves the participant prepared');
	my ($wout, $werr) = finish_psql($w);
	cmp_ok(time() - $t_rel, '>=', 0.7, 'the origin waited its slop');
	is($werr, '', 'and its own COMMIT PREPARED found the transaction prepared (recovery had not committed it)');
	ok(wait_prepared_count($_, 0), 'nothing is left prepared on ' . $_->name) for @nodes;
	unlink $gateR;
	my ($out, $err) = finish_psql($reader);
	is($err, '', 'the reader finishes');
	is($out, "ma,ma\n", 'and read one state: the round that straddled the commit was refused');
	set_slop(200);
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# L-A: the start of a transaction that did not get to its commit is not the start of the next one
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	my $h = $n1->background_psql('postgres', on_error_stop => 0);
	$h->query("SET kingres_shard.fault_injection = 'after_log:error'");
	$h->query("BEGIN; UPDATE public.kv SET val = 'la' WHERE id IN ($k1, $k2); COMMIT");
	$h->query("RESET kingres_shard.fault_injection");
	select(undef, undef, undef, 0.6);	# longer than dtx_window: a stale start would be older than the window
	my $c0 = av_counter($n1, 'dtx_commit_overrun_total');
	my $t0 = time();
	$h->query("UPDATE public.kv SET val = 'la2' WHERE id = $k1");
	cmp_ok(time() - $t0, '<', 0.18, 'a commit of a one-node write in the same session does not wait');
	is(av_counter($n1, 'dtx_commit_overrun_total'), $c0, 'and is not counted as a slow commit');
	$h->quit;
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# M1: a wait for a young node is not a round
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	set_window(1000);
	$n2->restart;
	$n2->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'restarted')});
	select(undef, undef, undef, 0.3);
	is($n2->safe_psql('postgres', q{SELECT young FROM kingres.av_node_status()}), 't', 'node 2 is young after its restart (Wt + dtx_window =  3400 ms)');
	my ($rc, $out, $err) = with_opts([ 'kingres_shard.av_max_rounds=3', 'kingres_shard.av_young_wait=20000', 'kingres_shard.av_wait_timeout=20000' ],
		sub { run_sql($n1, $all, extra_params => ['-v', 'VERBOSITY=verbose']) });
	is($err, '', 'with av_max_rounds = 3 the statement waits for the young node (about ten waits of 100 ms) and does not fail');
	is($out, '3', 'and answers');
	set_window(300);
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# M2: a restart after a crash of a backend is a start of the instance
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	av_wait_ready($n3);
	my $boot = $n3->safe_psql('postgres', q{SELECT kingres.av_boot_id()});
	is($n3->safe_psql('postgres', q{SELECT young FROM kingres.av_node_status()}), 'f', 'node 3 is not young');
	my $h = $n3->background_psql('postgres');
	my $pid = $h->query_safe('SELECT pg_backend_pid()');
	chomp $pid;
	kill 'KILL', $pid;
	eval { $h->quit };
	ok($n3->poll_query_until('postgres', q{SELECT true}), 'node 3 restarts after the crash');
	isnt($n3->safe_psql('postgres', q{SELECT kingres.av_boot_id()}), $boot, 'the boot id is a new one');
	is($n3->safe_psql('postgres', q{SELECT young FROM kingres.av_node_status()}), 't', 'and the node is young');
	is($n3->safe_psql('postgres', q{SELECT kingres.internal_av_last_prepare_us() > 0}), 't', 'the last-prepare mark is not 0: nothing before the crash can be told');
	$n3->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'crashed')});
	av_wait_ready($n3);
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# M3: the validation is not quadratic, and a report has a size cap
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	my $n = 60000;
	my $ids = $n1->safe_psql('postgres', "SELECT '{' || string_agg('kingres_h1_1_100_' || i || '_p1.2', ',') || '}' FROM generate_series(1, $n) i");
	my $parts = '{' . join(',', ('1.2') x $n) . '}';
	my $ages = '{' . join(',', ('100000') x $n) . '}';
	my $t0 = time();
	my $r = validate(1000000, report(group_id => 1, cand_ids => $ids, cand_parts => $parts, cand_ages => $ages), report(group_id => 2, cand_ids => $ids, cand_parts => $parts, cand_ages => $ages));
	is($r, 'ok', "60000 rows at each of two groups validate");
	cmp_ok(time() - $t0, '<', 20, 'in seconds, not in the minutes that a quadratic search takes');

	# the cap: a real transaction (it sets the last-prepare mark), then more recent rows than the cap
	$n2->append_conf('postgresql.conf', "kingres_shard.av_max_report_rows = 50\n");
	$n2->reload;
	ok($n2->poll_query_until('postgres', q{SELECT current_setting('kingres_shard.av_max_report_rows') = '50'}), 'the cap is 50 on node 2');
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; UPDATE public.kv SET val = 'm3' WHERE id IN ($k1, $k2); COMMIT;");
	$n2->safe_psql('postgres', q{INSERT INTO kingres.dtx_member SELECT 'kingres_h9_1_1_' || i || '_p1.2', '{1,2}', pg_current_xact_id(), kingres.av_boot_id(), kingres.mono_us() FROM generate_series(1, 60) i});
	($rc, $out, $err) = run_sql($n1, "SELECT count(*) FROM public.kv", extra_params => ['-v', 'VERBOSITY=verbose']);
	like($err, qr/KS024.*member rows in the window of the report, more than kingres_shard.av_max_report_rows/s, 'a group that lists more rows than the cap fails the statement as evidence missing');
	$n2->safe_psql('postgres', q{DELETE FROM kingres.dtx_member WHERE dtx_id LIKE 'kingres_h9_%'});
	$n2->append_conf('postgresql.conf', "kingres_shard.av_max_report_rows = 100000\n");
	$n2->reload;
	ok($n2->poll_query_until('postgres', q{SELECT current_setting('kingres_shard.av_max_report_rows') = '100000'}), 'the cap is back');
	is($n1->safe_psql('postgres', "SELECT count(*) FROM public.kv"), '3', 'and the statement works');
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# M4: the coordinator's own settings
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	# the statement reads groups 1 and 2; node 1 is only its coordinator, with other settings than the cluster expects
	my $q = "SELECT string_agg(val, ',' ORDER BY id) FROM public.kv WHERE id IN ($k1, $k2)";
	$n1->append_conf('postgresql.conf', "kingres_shard.av_slop = 250\n");
	$n1->reload;
	ok($n1->poll_query_until('postgres', q{SELECT av_slop_ms = 250 FROM kingres.av_node_status()}), 'node 1 has another slop');
	my ($rc, $out, $err) = run_sql($n1, $q, extra_params => ['-v', 'VERBOSITY=verbose']);
	like($err, qr/KS024.*the settings of this node \(the coordinator of the statement\) are not the ones the cluster expects/s, 'the coordinator with other settings fails the statement');
	$n1->append_conf('postgresql.conf', "kingres_shard.av_slop = 200\n");
	$n1->reload;
	ok($n1->poll_query_until('postgres', q{SELECT av_slop_ms = 200 FROM kingres.av_node_status()}), 'node 1 has the slop of the cluster again');
	is($n1->safe_psql('postgres', $q), 'm3,m3', 'and the statement works');
}

# ---------------------------------------------------------------------------------------------------------------------------------------------------------
# M5: who may write a member row; L2: only the prepared transactions of this database
# ---------------------------------------------------------------------------------------------------------------------------------------------------------
{
	# a session that another node opened (the statement of a user runs in one) cannot write the member row of a transaction it did not start: it does not have the key
	my $fake = 'kingres_h0_1_4242_9_p0.1';
	my $tag = $n1->safe_psql('postgres', "SELECT kingres.internal_gid_tag('$fake')");
	my $exec = sub { my ($sql) = @_; my ($rc, $o, $e) = run_sql($n1, "SELECT kingres.internal_node_exec(2, \$q\$$sql\$q\$, 10000)", extra_params => ['-v', 'VERBOSITY=verbose']); return ($rc, $e); };
	my ($rc, $e) = $exec->("SET kingres_shard.forward_dtx = '1:4242:1'; SELECT kingres.internal_av_record('$fake', '{0,1}', 'deadbeefdeadbeef')");
	isnt($rc, 0, 'a forged row is refused in a session of another node, even with the label of the pid set by the session');
	like($e, qr/42501|not of a distributed transaction of this cluster/, '... as a privilege error');
	($rc, $e) = $exec->("SELECT kingres.internal_av_record('$fake', '{0,2}', '$tag')");
	isnt($rc, 0, 'the right tag with other participants than the name says is refused');
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM kingres.dtx_member WHERE dtx_id = 'kingres_h0_1_4242_9_p0.1'}), '0', 'nothing was written');
	($rc, $e) = $exec->("SELECT kingres.internal_av_record('$fake', '{0,1}', '$tag')");
	is($rc, 0, 'the real call of the origin (the keyed tag of the name) is accepted');
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM kingres.dtx_member WHERE dtx_id = 'kingres_h0_1_4242_9_p0.1'}), '1', 'and writes its row');
	$n2->safe_psql('postgres', q{DELETE FROM kingres.dtx_member WHERE dtx_id = 'kingres_h0_1_4242_9_p0.1'});

	my $body = 'kingres_h0_1_999_999_p0.1_2';
	my $btag = $n1->safe_psql('postgres', "SELECT kingres.internal_gid_tag('$body')");
	$n1->safe_psql('postgres', 'CREATE DATABASE other');
	$n1->safe_psql('other', "BEGIN; SELECT 1; PREPARE TRANSACTION '${body}_$btag'");
	is($n1->safe_psql('postgres', q{SELECT cardinality(pend_ids) FROM kingres.av_report(600000)}), '0', 'a prepared transaction of another database is not pending here');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM pg_prepared_xacts}), '1', '(it exists on the instance)');
	$n1->safe_psql('other', "ROLLBACK PREPARED '${body}_$btag'");
}

done_testing();
