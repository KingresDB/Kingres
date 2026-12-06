# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/371_av_record.pl: atomic visibility of distributed transactions, increment P8-1 rest (design/phase8-atomic-visibility.md, 4.1): the member row that
# every participant writes in the batch of its PREPARE and the origin in its own transaction, the participants in the name of the prepared transaction
# (and recovery's reading of that name), the bound of the prepare phase (dtx_window and its action), the check of the settings of an origin, the bound on
# the participants, the garbage collection with the confirmation of every participant (and what keeps a row), the row cap and the watcher.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group run_sql prepared_count wait_prepared_count wait_for_fault_file start_psql finish_psql);

my ($n1, $n2, $n3) = make_cluster('avr', 3);

$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');

# a small window and a short retention, the same on every node (the settings hash of a cluster must agree)
for my $n ($n1, $n2, $n3)
{
	$n->append_conf('postgresql.conf', "kingres_shard.dtx_window = 100\nkingres_shard.av_slop = 10\nkingres_shard.dtx_member_retention = 1000\n");
	$n->reload;
}

my %k;
$k{$_} = [ keys_of_group($n1, 1, $_, 40) ] for (0 .. 2);
my $next = 0;
sub fresh
{
	my ($g) = @_;
	return $k{$g}[$next++];
}

sub members
{
	my ($n) = @_;
	return $n->safe_psql('postgres', 'SELECT count(*) FROM kingres.dtx_member');
}

sub no_prepared
{
	my ($label) = @_;
	is(prepared_count($_), '0', "$label: no prepared transaction on " . $_->name) for ($n1, $n2, $n3);
}

# --- mode off: nothing is written and the name carries no participants
{
	my ($a, $b) = (fresh(1), fresh(2));
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	is($err, '', 'a two-node transaction commits with atomic visibility off');
	is(members($_), '0', 'no member row on ' . $_->name . ' in the mode off') for ($n1, $n2, $n3);
	unlike($n1->safe_psql('postgres', 'SELECT string_agg(gid, $$ $$) FROM kingres.dtx_log'), qr/_p[0-9.]+_/, 'the name has no participants component in the mode off');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
}

# --- the mode record on every node: one member row at every participant, the same dtx_id, the participants in the name
for my $n ($n1, $n2, $n3)
{
	$n->safe_psql('postgres', q{SELECT kingres.av_set_mode('record', 'autocommit')});
}
my $dtx;
{
	my ($a, $b) = (fresh(1), fresh(2));
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	is($err, '', 'a two-node transaction commits in the mode record');
	no_prepared('after the commit');
	is(members($_), '1', 'one member row on ' . $_->name) for ($n1, $n2, $n3);
	$dtx = $n2->safe_psql('postgres', 'SELECT dtx_id FROM kingres.dtx_member');
	is($n1->safe_psql('postgres', 'SELECT dtx_id FROM kingres.dtx_member'), $dtx, 'the origin has the same dtx_id');
	is($n3->safe_psql('postgres', 'SELECT dtx_id FROM kingres.dtx_member'), $dtx, 'and so has the third node');
	like($dtx, qr/^kingres_h0_[0-9]+_[0-9]+_[0-9]+_p0\.1\.2$/, 'the dtx_id is the name up to and including the participants (origin group 0, groups 0, 1 and 2)');
	is($_->safe_psql('postgres', 'SELECT parts::text FROM kingres.dtx_member'), '{0,1,2}', 'the participants are group ids, origin included, on ' . $_->name) for ($n1, $n2, $n3);
	is($_->safe_psql('postgres', q{SELECT boot_id = kingres.av_boot_id() AND mono_us > 0 AND mono_us <= kingres.mono_us() FROM kingres.dtx_member}), 't',
		'the boot id and the clock of the node itself on ' . $_->name) for ($n1, $n2, $n3);
	is($_->safe_psql('postgres', q{SELECT xid < pg_current_xact_id() FROM kingres.dtx_member}), 't', 'the xid of the row is the node own transaction id on ' . $_->name) for ($n1, $n2, $n3);
	my $gids = $n1->safe_psql('postgres', 'SELECT string_agg(gid, $$ $$ ORDER BY gid) FROM kingres.dtx_log');
	like($gids, qr/kingres_h0_[0-9]+_[0-9]+_[0-9]+_p0\.1\.2_[12]_[0-9a-f]{16}/, 'the names of the prepared transactions carry the participants and end with the tag');
	my ($g1) = split / /, $gids;
	is($n1->safe_psql('postgres', "SELECT kingres.internal_gid_dtx_id('$g1')"), $dtx, 'the dtx_id is read back from the name');
	is($n1->safe_psql('postgres', "SELECT kingres.internal_gid_parts('$g1')::text"), '{0,1,2}', 'so are the participants');
	is($n1->safe_psql('postgres', "SELECT kingres.internal_gid_class('$g1')"), 'tagged', 'recovery knows the new form of the name (tagged)');
	(my $forged = $g1) =~ s/.$/z/;
	is($n1->safe_psql('postgres', "SELECT kingres.internal_gid_class('$forged')"), 'none', 'a name with a tag that is not hexadecimal is not ours');
	($forged = $g1) =~ s/p0\.1\.2/p0.1.3/;
	is($n1->safe_psql('postgres', "SELECT kingres.internal_gid_class('$forged')"), 'forged', 'a forged participant list fails the tag');
	is($n1->safe_psql('postgres', "SELECT kingres.internal_gid_parts('$forged') IS NULL"), 't', '... and gives no participants');
	is($n1->safe_psql('postgres', q{SELECT kingres.internal_gid_parts('kingres_h0_1_2_3_4_deadbeefdeadbeef') IS NULL}), 't', 'a name without participants gives none');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
}

# --- the origin writes locally too: its group counts once; the third node is no participant
{
	my ($a, $b) = (fresh(0), fresh(1));
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	is($err, '', 'a transaction with a local part commits');
	is(members($n1), '2', 'the origin has a second row');
	is(members($n2), '2', 'node 2 has a second row');
	is(members($n3), '1', 'node 3 took no part in it');
	is($n1->safe_psql('postgres', q{SELECT parts::text FROM kingres.dtx_member WHERE dtx_id <> $$} . $dtx . q{$$}), '{0,1}', 'the participants of the second are groups 0 and 1');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
}

# --- a transaction that touches one node only is not a distributed transaction: no row
{
	my $a = fresh(1);
	my $before = members($n2);
	my ($rc, $out, $err) = run_sql($n1, "INSERT INTO public.kv VALUES ($a, 'solo')");
	is($err, '', 'a one-node write commits');
	is(members($n2), $before, 'it writes no member row');
}

# --- a rollback leaves no evidence
{
	my ($a, $b) = (fresh(1), fresh(2));
	my @before = (members($n2), members($n3));
	my ($rc, $out, $err) = run_sql($n1,
		"SET kingres_shard.fault_injection = 'after_prepare:error';\n"
		  . "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	isnt($rc, 0, 'a transaction that fails after its PREPAREs');
	no_prepared('after the failure');
	is(members($n2), $before[0], 'the rolled back transaction left no member row on node 2');
	is(members($n3), $before[1], '... nor on node 3');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
}

# --- the bound on the participants
{
	$n1->append_conf('postgresql.conf', "kingres_shard.av_max_parts = 2\n");
	$n1->reload;
	my ($a, $b) = (fresh(1), fresh(2));
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;",
		extra_params => ['-v', 'VERBOSITY=verbose']);
	isnt($rc, 0, 'a transaction with three participants is refused when av_max_parts is 2');
	like($err, qr/54000.*more than kingres_shard.av_max_parts/s, '... with program_limit_exceeded, before anything is prepared');
	no_prepared('after the refusal');
	is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.kv WHERE id IN (' . join(',', $a, $b) . ')'), '0', 'nothing of it is committed');
	$n1->append_conf('postgresql.conf', "kingres_shard.av_max_parts = 16\n");
	$n1->reload;
}

# --- observe and enforce: an origin whose settings are not the ones the cluster expects does not start a distributed transaction
{
	$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('observe', 'autocommit')});
	my ($a, $b) = (fresh(1), fresh(2));
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;", extra_params => ['-v', 'VERBOSITY=verbose']);
	isnt($rc, 0, 'in observe an origin with no pushed cluster state refuses a distributed transaction');
	like($err, qr/KS024.*settings for atomic visibility/s, '... with the evidence-missing code');
	$n1->safe_psql('postgres', q{SELECT kingres.av_push_cluster(true, 'not-the-hash', 1, '')});
	($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;", extra_params => ['-v', 'VERBOSITY=verbose']);
	like($err, qr/KS024/, 'a pushed hash that is not the origin own is refused too');
	no_prepared('after the refusals');
	my $h = $n1->safe_psql('postgres', q{SELECT kingres.internal_av_settings_hash(true, 100, 10, 1000, 'count')});
	is($n1->safe_psql('postgres', q{SELECT settings_hash FROM kingres.av_node_status()}), $h, 'the status shows the hash of the settings in force');
	$n1->safe_psql('postgres', qq{SELECT kingres.av_push_cluster(true, '$h', 2, '')});
	($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	is($err, '', 'with the hash the cluster expects the transaction commits');
	$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('record', 'autocommit')});
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
}

# --- the bound of the prepare phase: counted in every mode, a rollback only with the action rollback and a recording database
sub slow_commit
{
	my ($tag) = @_;
	my ($a, $b) = (fresh(1), fresh(2));
	my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_${tag}_$$";
	append_to_file($gate, 'x');
	my $p = start_psql($n1,
		"SET kingres_shard.fault_injection = 'after_first_prepare:wait:$gate'; BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	ok(wait_for_fault_file("$gate.reached", 60), "the prepare phase is held ($tag)");
	select(undef, undef, undef, 0.5);
	unlink $gate;
	my ($out, $err) = finish_psql($p);
	return ($a, $b, $err);
}
sub overruns
{
	return $n1->safe_psql('postgres', q{SELECT value FROM kingres.av_metrics() WHERE name = 'dtx_window_overrun_total'});
}
{
	is(overruns(), '0', 'no overrun yet');
	is($n1->safe_psql('postgres', q{SELECT last_overrun_age_ms IS NULL FROM kingres.av_node_status()}), 't', '... and no age of a last overrun');
	my ($a, $b, $err) = slow_commit('count');
	is($err, '', 'with the action count a slow prepare phase only counts');
	is(overruns(), '1', 'the overrun is counted');
	is($n1->safe_psql('postgres', q{SELECT last_overrun_age_ms BETWEEN 0 AND 60000 FROM kingres.av_node_status()}), 't', '... and the status has its age');
	is($n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id IN ($a, $b)"), '2', 'the transaction is committed');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');

	$n1->safe_psql('postgres', q{SELECT kingres.av_set_window_action('rollback')});
	ok($n1->poll_query_until('postgres', q{SELECT window_action = 'rollback' FROM kingres.av_node_status()}), 'the action is rollback');
	($a, $b, $err) = slow_commit('rollback');
	like($err, qr/prepare phase of this distributed transaction took .* longer than kingres_shard.dtx_window/, 'with the action rollback the slow transaction is refused');
	is(overruns(), '2', 'the overrun is counted');
	is($n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id IN ($a, $b)"), '0', 'nothing of it is committed');
	ok(wait_prepared_count($n2, 0) && wait_prepared_count($n3, 0), 'the prepared transactions are rolled back before the decision');
	is($n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.dtx_log'), '0', 'no decision was written');

	# the action does not change a database that does not record
	$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('off', 'autocommit')});
	($a, $b, $err) = slow_commit('off');
	is($err, '', 'with the mode off even the action rollback leaves the transaction alone');
	is(overruns(), '3', '... but the overrun is counted in every mode');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
	$n1->safe_psql('postgres', q{SELECT kingres.av_set_window_action('count')});
	ok($n1->poll_query_until('postgres', q{SELECT window_action = 'count' FROM kingres.av_node_status()}), 'the action is count again');
	$n1->safe_psql('postgres', q{SELECT kingres.av_set_mode('record', 'autocommit')});
}

# --- recovery reads the new names
sub crash_scenario
{
	my ($point, $keys) = @_;
	my ($a, $b, $c) = @$keys;
	my ($rc, $out, $err) = run_sql($n1,
		"SET kingres_shard.fault_injection = '$point:kill';\n"
		  . "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); INSERT INTO public.kv VALUES ($c, 'c'); COMMIT;");
	isnt($rc, 0, "the origin dies at $point");
	$n1->stop("immediate", fail_ok => 1);
	$n1->start;
}
{
	my @keys = (fresh(0), fresh(1), fresh(2));
	my @before = (members($n1), members($n2), members($n3));
	crash_scenario('after_commit', \@keys);
	is(prepared_count($n2), '1', 'prepared on node 2 (the decision is durable at the origin)');
	is(members($n1), $before[0] + 1, 'the member row of the origin is committed with its decision');
	is(members($n2), $before[1], '... and the one of node 2 is not visible while it is prepared');
	$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');	# the first sighting of a decision of a recording database starts its wait of av_slop (M-A)
	is($n1->safe_psql('postgres', 'SELECT pg_sleep(0.7), kingres.recover_prepared_transactions()'), '|2', 'recovery commits both of the new form of name, av_slop after it first saw the decision');
	no_prepared('after recovery');
	is(members($_->[0]), $before[$_->[1]] + 1, 'the member row of ' . $_->[0]->name . ' is visible after the commit') for ([ $n1, 0 ], [ $n2, 1 ], [ $n3, 2 ]);
	is($n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id IN ($keys[0], $keys[1], $keys[2])"), '3', 'all three parts are committed');
}
{
	my @keys = (fresh(0), fresh(1), fresh(2));
	my @before = (members($n1), members($n2), members($n3));
	crash_scenario('after_prepare', \@keys);
	is($n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()'), '2', 'recovery rolls both back (no decision)');
	no_prepared('after recovery of the rollback');
	is(members($_->[0]), $before[$_->[1]], 'no member row of the rolled back transaction on ' . $_->[0]->name) for ([ $n1, 0 ], [ $n2, 1 ], [ $n3, 2 ]);
}

# --- the garbage collection: a row goes only when every participant has confirmed it
{
	# wait until every row is past the retention (the effective retention is the larger of the setting and 2 * Wt)
	select(undef, undef, undef, 1.6);
	my $before = members($n1);
	cmp_ok($before, '>=', 3, 'rows are waiting for the collector');
	is($n1->safe_psql('postgres', q{SELECT kingres.internal_av_cap_mark()}), 'f', 'the cap is not reached');
	my $removed = $n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	cmp_ok($removed, '>', 0, 'the collector at node 1 removed rows');
	is(members($n1), $before - $removed, '... the number it says');
	# the other nodes: their rows go when node 1 answers "none" (it removed its own) and the node itself has none prepared
	$n2->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	$n3->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	$n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	is(members($_), '0', 'every member row is gone on ' . $_->name) for ($n1, $n2, $n3);
}
{
	# a decided transaction that is still prepared at the participants keeps the row of the origin (M1): the origin has committed, COMMIT PREPARED is not sent yet
	my @keys = (fresh(0), fresh(1), fresh(2));
	my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_m1_$$";
	append_to_file($gate, 'x');
	my $p = start_psql($n1,
		"SET kingres_shard.fault_injection = 'after_commit:wait:$gate'; BEGIN; INSERT INTO public.kv VALUES ($keys[0], 'a'); INSERT INTO public.kv VALUES ($keys[1], 'b'); INSERT INTO public.kv VALUES ($keys[2], 'c'); COMMIT;");
	ok(wait_for_fault_file("$gate.reached", 60), 'the commit is held after the decision');
	is(members($n1), '1', 'the origin has its row (the decision is committed)');
	is(members($n2), '0', 'node 2 has none that is visible (its transaction is prepared)');
	select(undef, undef, undef, 1.6);
	is($n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()}), '0', 'the origin removes nothing while its participants hold the transaction prepared');
	is(members($n1), '1', '... the row stays');
	unlink $gate;
	finish_psql($p);
	ok(wait_prepared_count($n2, 0) && wait_prepared_count($n3, 0), 'the second phase finishes');
	select(undef, undef, undef, 1.6);
	$n2->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	$n3->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	$n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	is(members($_), '0', 'once it is decided everywhere the rows are removed on ' . $_->name) for ($n1, $n2, $n3);
}
{
	# the confirmation of the participant: a participant that cannot be asked keeps the rows
	my ($a, $b) = (fresh(1), fresh(2));
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	is($err, '', 'a transaction for the confirmation test');
	select(undef, undef, undef, 1.6);
	$n3->stop;
	is($n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()}), '0', 'with node 3 down the origin removes nothing (no answer is not a confirmation)');
	is(members($n1), '1', '... its row stays');
	$n3->start;
	select(undef, undef, undef, 1.6);	# rows of an earlier boot are old once this instance has run longer than the retention
	$n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	$n2->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	$n3->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	$n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	is(members($_), '0', 'with node 3 back every row is removed on ' . $_->name) for ($n1, $n2, $n3);
}

# --- the row cap: the group is marked not ready first, and only then are the oldest rows removed
{
	$n1->append_conf('postgresql.conf', "kingres_shard.dtx_member_max_rows = 1000\n");
	$n1->reload;
	$n1->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'before the cap')});
	$n1->safe_psql('postgres', q{
		INSERT INTO kingres.dtx_member SELECT 'kingres_h0_1_1_' || i || '_p0.1', '{0,1}', pg_current_xact_id(), kingres.av_boot_id(), kingres.mono_us() + i
		  FROM generate_series(1, 1100) i;
		ANALYZE kingres.dtx_member});
	is($n1->safe_psql('postgres', q{SELECT kingres.internal_av_cap_mark()}), 't', 'over the cap the group is marked');
	is($n1->safe_psql('postgres', q{SELECT group_ready || ',' || group_note FROM kingres.av_node_status()}), 'false,dtx_member row cap', 'not ready, with the note of the cap');
	$n1->safe_psql('postgres', q{SELECT kingres.internal_av_gc()});
	cmp_ok(members($n1), '<=', 1000, 'the collector brings the table down to the cap');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.dtx_member WHERE dtx_id = 'kingres_h0_1_1_1100_p0.1'}), '1', '... removing the oldest rows and keeping the newest');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.dtx_member WHERE dtx_id = 'kingres_h0_1_1_1_p0.1'}), '0', '... the oldest is gone');
	$n1->safe_psql('postgres', q{DELETE FROM kingres.dtx_member});
}

# --- the watcher: the node is young after its start, and the instance counts what it measured
{
	is($n2->safe_psql('postgres', q{SELECT clock_anomaly FROM kingres.av_node_status()}), 'f', 'no clock anomaly');
	$n2->restart;
	is($n2->safe_psql('postgres', q{SELECT young FROM kingres.av_node_status()}), 't', 'a node that restarted is young');
	ok($n2->poll_query_until('postgres', q{SELECT NOT young FROM kingres.av_node_status()}), 'and is not young after Wt + dtx_window');
}

# --- privileges: the evidence is for node sessions and superusers
{
	$n1->safe_psql('postgres', q{CREATE ROLE av_plain2 LOGIN});
	for my $call (q{SELECT kingres.internal_av_record('kingres_h0_1_1_1_p0.1', '{0,1}', 'x')}, q{SELECT kingres.internal_av_gc()}, q{SELECT * FROM kingres.internal_av_confirm('{a}')},
		q{SELECT kingres.internal_av_horizon()}, q{SELECT kingres.internal_gid_parts('x')})
	{
		my ($rc, $out, $err) = run_sql($n1, $call, extra_params => ['-U', 'av_plain2', '-v', 'VERBOSITY=verbose']);
		like($err, qr/42501/, "a plain role is refused: $call");
	}
}

done_testing();
