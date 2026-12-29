# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# What a change of a table used to lose without a word: a change of a partition made while the table is distributed, a NOT NULL or a
# privilege that only a partition has, the membership of the table in a publication, and the statistics target of a column.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use IPC::Run ();
use KingresShardTest qw(make_cluster run_sql wait_for_fault_file);

my @nodes = make_cluster('lp', 2, logical => 1, recovery_interval => 2);
my ($n1) = @nodes;
$_->safe_psql('postgres', 'CREATE ROLE rd NOLOGIN') for @nodes;
sub q1 { return $n1->safe_psql('postgres', $_[0]); }

sub background
{
	my (@sql) = @_;
	my %s = (out => '', err => '');
	$s{h} = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres', map { ('-c', $_) } @sql ], '>', \$s{out}, '2>', \$s{err});
	return \%s;
}
sub parted
{
	my ($t) = @_;
	q1("CREATE TABLE public.$t (id int PRIMARY KEY, v int) PARTITION BY RANGE (id);
		CREATE TABLE public.${t}_p1 PARTITION OF public.$t FOR VALUES FROM (0) TO (1000);
		INSERT INTO public.$t SELECT g, g FROM generate_series(1, 40) g");
	return;
}
sub distribute { return "SELECT kingres.create_distributed_table('public.$_[0]', 'id', bucket_count => 2)"; }
sub distributed { return q1("SELECT count(*) FROM kingres.dist_table WHERE relid = 'public.$_[0]'::regclass"); }

# ---- a change of a partition that another session has not committed when the call starts
for my $c (
	[ 'u_idx', 'CREATE INDEX u_idx_i ON public.u_idx_p1 (v)', qr/partition "u_idx_p1" has .* of its own/ ],
	[ 'u_nn', 'ALTER TABLE public.u_nn_p1 ALTER COLUMN v SET NOT NULL', qr/NOT NULL on its partition "public.u_nn_p1" only/ ],
	[ 'u_trg', 'CREATE TRIGGER t BEFORE UPDATE ON public.u_trg_p1 FOR EACH ROW EXECUTE FUNCTION suppress_redundant_updates_trigger()', qr/trigger "t" of its partition/ ],
	[ 'u_grant', 'GRANT SELECT ON public.u_grant_p1 TO rd', qr/WARNING: .*privileges on partition "public.u_grant_p1" are not carried/ ])
{
	my ($t, $ddl, $expect) = @$c;
	parted($t);
	my $holder = $n1->background_psql('postgres', on_error_stop => 1);
	$holder->query_safe('BEGIN');
	$holder->query_safe($ddl);
	my $call = background(distribute($t));
	ok($n1->poll_query_until('postgres', 'SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)'), "$t: the call waits");
	$holder->query_safe('COMMIT');
	$holder->quit;
	$call->{h}->finish;
	like($call->{err}, $expect, "$t: the change is seen");
}

# ---- a change made while the call runs waits, and then fails or is in the new table: it does not succeed and vanish
for my $c (
	[ 'm_idx', 'CREATE INDEX m_idx_i ON public.m_idx_p1 (v)' ],
	[ 'm_nn', 'ALTER TABLE public.m_nn_p1 ALTER COLUMN v SET NOT NULL' ],
	[ 'm_trg', 'CREATE TRIGGER t BEFORE UPDATE ON public.m_trg_p1 FOR EACH ROW EXECUTE FUNCTION suppress_redundant_updates_trigger()' ],
	[ 'm_grant', 'GRANT SELECT ON public.m_grant_p1 TO rd' ],
	[ 'm_pgrant', 'GRANT SELECT ON public.m_pgrant TO rd', "SELECT has_table_privilege('rd', 'public.m_pgrant', 'SELECT')" ],
	[ 'm_cgrant', 'GRANT SELECT (v) ON public.m_cgrant TO rd', "SELECT has_column_privilege('rd', 'public.m_cgrant', 'v', 'SELECT')" ],
	[ 'm_aidx', 'ALTER INDEX public.m_aidx_pkey SET (fillfactor = 50)', "SELECT reloptions::text LIKE '%fillfactor=50%' FROM pg_class WHERE oid = 'public.m_aidx_pkey'::regclass" ])
{
	my ($t, $ddl, $there) = @$c;
	if ($t eq 'm_aidx') { q1("CREATE TABLE public.$t (id int PRIMARY KEY, v int)"); }
	else { parted($t); }
	my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_$t";
	append_to_file($gate, 'x');
	my $call = background("SET kingres_shard.fault_injection = 'distribute_after_shadow:wait:$gate'", distribute($t));
	ok(wait_for_fault_file("$gate.reached", 60), "$t: the call is held");
	my $other = background($ddl);
	ok($n1->poll_query_until('postgres', 'SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)'), "$t: the statement waits");
	unlink $gate;
	$call->{h}->finish;
	$other->{h}->finish;
	note("$t: the statement was ", $other->{err} =~ /(ERROR:[^\n]*)/ ? "refused: $1" : "applied");
	unlike($call->{err}, qr/ERROR/, "$t: distributed") or diag($call->{err});
	ok($other->{err} =~ /ERROR/ || (defined $there && q1($there) eq 't'), "$t: the statement fails, or what it did is in the new table")
	  or diag($other->{err});
	  unlike($other->{err}, qr/deadlock/, "$t: without a deadlock");
}

# ---- what only a partition has
parted('n_nn');
q1('ALTER TABLE public.n_nn_p1 ALTER COLUMN v SET NOT NULL');
like(q1("SELECT string_agg(severity || ' ' || detail, ';') FROM kingres.table_change_report('distribute', 'public.n_nn', '{\"column\":\"id\"}')"),
	qr/blocker .*NOT NULL on its partition "public.n_nn_p1" only/, 'the report names the NOT NULL of a partition as a blocker');
my ($rc, $out, $err) = run_sql($n1, distribute('n_nn'));
like($err, qr/NOT NULL on its partition "public.n_nn_p1" only/, 'and the call refuses it');
is(distributed('n_nn'), '0', 'nothing is changed');
parted('n_acl');
q1('GRANT SELECT ON public.n_acl_p1 TO rd; ALTER TABLE public.n_acl_p1 ALTER COLUMN v SET STATISTICS 77');
like(q1("SELECT string_agg(severity || ' ' || detail, ';') FROM kingres.table_change_report('distribute', 'public.n_acl', '{\"column\":\"id\"}')"),
	qr/warning the privileges on partition "public.n_acl_p1"/, 'the report names the privileges of a partition');
($rc, $out, $err) = run_sql($n1, distribute('n_acl'));
is($rc, 0, 'distributed');
like($err, qr/WARNING: .*privileges on partition "public.n_acl_p1".*WARNING: .*statistics target of column "v" of partition "public.n_acl_p1"/s, 'and the call warns');

# ---- statistics targets of the columns of the table are carried
my $target = "SELECT attstattarget FROM pg_attribute WHERE attrelid = 'public.st'::regclass AND attname = 'v'";
q1('CREATE TABLE public.st (id int PRIMARY KEY, v int); ALTER TABLE public.st ALTER COLUMN v SET STATISTICS 250');
unlike(q1("SELECT coalesce(string_agg(detail, ';'), '') FROM kingres.table_change_report('distribute', 'public.st', '{\"column\":\"id\"}')"),
	qr/statistics target/, 'the report does not call the statistics target lost');
for my $c ([ 'distribute', distribute('st') ], [ 'alter', "SELECT kingres.alter_distributed_table('public.st', bucket_count => 3)" ],
	[ 'online alter', "SELECT kingres.alter_distributed_table_concurrently('public.st', bucket_count => 4)" ],
	[ 'undistribute', "SELECT kingres.undistribute_table('public.st')" ],
	[ 'online distribute', "SELECT kingres.create_distributed_table_concurrently('public.st', 'id', bucket_count => 2)" ])
{
	my ($what, $call) = @$c;
	($rc, $out, $err) = run_sql($n1, $call);
	is($rc, 0, "$what: done") or diag($err);
	is(q1($target), '250', "$what: the statistics target is carried");
}

# ---- publications
q1('CREATE PUBLICATION userpub');
my %change = (
	alter => "SELECT kingres.alter_distributed_table('public.\@T', bucket_count => 3)",
	undist => "SELECT kingres.undistribute_table('public.\@T')",
	oalter => "SELECT kingres.alter_distributed_table_concurrently('public.\@T', bucket_count => 3)",
	oundist => "SELECT kingres.undistribute_table_concurrently('public.\@T')",
	odist => "SELECT kingres.create_distributed_table_concurrently('public.\@T', 'id', bucket_count => 2)");
sub published
{
	return q1("SELECT count(*) FROM pg_publication_tables WHERE pubname = 'userpub' AND tablename ~ '^$_[0]'");
}
sub table_as_it_was { return q1("SELECT c.oid || ' ' || (SELECT count(*) FROM public.$_[0]) FROM pg_class c WHERE c.oid = 'public.$_[0]'::regclass"); }
sub setup
{
	my ($t, $dist) = @_;
	q1("CREATE TABLE public.$t (id int PRIMARY KEY, v int); INSERT INTO public.$t SELECT g, g FROM generate_series(1, 40) g");
	q1(distribute($t)) if $dist;
	return;
}
for my $op (qw(alter undist oalter oundist))
{
	my $t = "pb_$op";
	setup($t, 1);
	q1("ALTER PUBLICATION userpub ADD TABLE public.$t");
	my $before = table_as_it_was($t);
	(my $call = $change{$op}) =~ s/\@T/$t/;
	($rc, $out, $err) = run_sql($n1, $call);
	like($err, qr/publication "userpub" publishes/, "$op: refused, the publication is named");
	is(table_as_it_was($t), $before, "$op: the table is as before");
	ok(published($t) > 0, "$op: and still published");
}
# a table that is added to a publication while an online operation runs
for my $op (qw(odist oalter oundist))
{
	my $t = "pl_$op";
	setup($t, $op ne 'odist');
	(my $call = $change{$op}) =~ s/\@T/$t/;
	my $before = table_as_it_was($t);
	my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_$t";
	append_to_file($gate, 'x');
	my $run = background("SET kingres_shard.fault_injection = 'rebuild_after_copy:wait:$gate'", $call);
	ok(wait_for_fault_file("$gate.reached", 60), "$op: held after the copy");
	q1("ALTER PUBLICATION userpub ADD TABLE public.$t");
	unlink $gate;
	$run->{h}->finish;
	like($run->{err}, qr/publication userpub publishes the old table/, "$op: the switch stops");
	q1('SELECT kingres.cancel_table_operation(max(op_id)) FROM kingres.table_operation');
	is(table_as_it_was($t), $before, "$op: the table is as before after the cancel");
	ok(published($t) > 0, "$op: and published");
}
# a publication of a schema keeps the new table; the caller is told what a subscriber has to do
q1('CREATE SCHEMA ps; CREATE PUBLICATION schemapub FOR TABLES IN SCHEMA ps; CREATE TABLE ps.s (id int PRIMARY KEY, v int)');
$nodes[1]->safe_psql('postgres', 'CREATE SCHEMA IF NOT EXISTS ps');
q1("SELECT kingres.create_distributed_table('ps.s', 'id', bucket_count => 2)");
($rc, $out, $err) = run_sql($n1, "SELECT kingres.alter_distributed_table('ps.s', bucket_count => 3)");
is($rc, 0, 'a table of a published schema is altered') or diag($err);
like($err, qr/WARNING: .*publication "schemapub" publishes every table or the schema/, 'with a warning');
ok(q1("SELECT count(*) FROM pg_publication_tables WHERE pubname = 'schemapub' AND schemaname = 'ps'") > 0, 'and the new table is published');

# ---- a reference table stays as it is on the node that keeps it, and so does a publication of it there
my $n2 = $nodes[1];
$n2->safe_psql('postgres', 'CREATE PUBLICATION userpub');
sub reference
{
	my ($t) = @_;
	q1("CREATE TABLE public.$t (id int PRIMARY KEY, v int); INSERT INTO public.$t SELECT g, g FROM generate_series(1, 40) g;
		SELECT kingres.create_reference_table('public.$t')");
	return;
}
my $undist = "SELECT kingres.undistribute_table('public.\@T'\@A)";
sub undist_of { my ($t, $args) = @_; (my $c = $undist) =~ s/\@T/$t/; $c =~ s/\@A/$args \/\/ ''/e; return $c; }

reference('rk');
q1('ALTER PUBLICATION userpub ADD TABLE public.rk');
($rc, $out, $err) = run_sql($n1, undist_of('rk'));
is($rc, 0, 'a reference table published on the node that keeps it is undistributed') or diag($err);
is(published('rk'), '1', 'and is still published');
reference('rd2');
$n2->safe_psql('postgres', 'ALTER PUBLICATION userpub ADD TABLE public.rd2');
($rc, $out, $err) = run_sql($n1, undist_of('rd2'));
like($err, qr/publication "userpub" publishes public.rd2 on node 2/, 'a publication on a node that loses the table is refused');
($rc, $out, $err) = run_sql($n1, undist_of('rd2', ', target_group => 1'));
is($rc, 0, 'and not when that node keeps it') or diag($err);
reference('rt');
q1('ALTER PUBLICATION userpub ADD TABLE public.rt');
($rc, $out, $err) = run_sql($n1, undist_of('rt', ', target_group => 1'));
like($err, qr/publication "userpub" publishes public.rt on node 1/, 'the map node that loses it is refused');

# the members of a foreign key component: each by its own method
reference('fr');
q1("CREATE TABLE public.fh (id int PRIMARY KEY, r int REFERENCES public.fr); INSERT INTO public.fh SELECT g, g FROM generate_series(1, 40) g;
	SELECT kingres.create_distributed_table('public.fh', 'id', bucket_count => 2); ALTER PUBLICATION userpub ADD TABLE public.fh");
my $casc = ', cascade_via_foreign_keys => true';
($rc, $out, $err) = run_sql($n1, undist_of('fr', $casc));
like($err, qr/publication "userpub" publishes public.fh/, 'a distributed member of the component is refused');
q1('ALTER PUBLICATION userpub DROP TABLE public.fh; ALTER PUBLICATION userpub ADD TABLE public.fr');
($rc, $out, $err) = run_sql($n1, undist_of('fh', $casc));
is($rc, 0, 'a reference member published on the node that keeps it is not') or diag($err);
is(published('fr'), '1', 'and is still published');

# ---- an online operation does not wait without limit for a transaction that changed the privileges of the table
# (GRANT on a distributed table holds the cluster lock itself, so this is about a table that is not distributed yet)
q1('CREATE TABLE public.other (id int)');
my $col = 0;
for my $c ([ 'gw_table', 'GRANT SELECT ON public.gw_table TO rd' ], [ 'gw_column', 'GRANT SELECT (v) ON public.gw_column TO rd' ])
{
	my ($t, $grant) = @$c;
	setup($t, 0);
	my $holder = $n1->background_psql('postgres', on_error_stop => 1);
	$holder->query_safe('BEGIN');
	$holder->query_safe($grant);
	($rc, $out, $err) = run_sql($n1, "SET statement_timeout = '40s'; " . ($change{odist} =~ s/\@T/$t/r));
	like($err, qr/could not lock the definition of table/, "$t: ends with a clear error while the GRANT is open");
	$col++;
	($rc, $out, $err) = run_sql($n1, "SET statement_timeout = '5s'; ALTER TABLE public.other ADD COLUMN c$col int");
	is($rc, 0, "$t: and another statement is not blocked behind it") or diag($err);
	$holder->query_safe('COMMIT');
	$holder->quit;
}
# the same when the GRANT comes between the start of the operation and the statements of the new table
{
	setup('gw_step', 0);
	my $id = q1("SELECT kingres.begin_table_operation('distribute', 'public.gw_step', '{\"column\":\"id\", \"bucket_count\": 2}')");
	my $holder = $n1->background_psql('postgres', on_error_stop => 1);
	$holder->query_safe('BEGIN');
	$holder->query_safe('GRANT SELECT ON public.gw_step TO rd');
	($rc, $out, $err) = run_sql($n1, "SET statement_timeout = '40s'; SELECT kingres.table_operation_advance($id, 'cleaning')");
	like($err, qr/could not lock the definition of table/, 'gw_step: the statements of the new table do not wait without limit either');
	$holder->query_safe('COMMIT');
	$holder->quit;
	($rc, $out, $err) = run_sql($n1, "SELECT kingres.table_operation_advance($id, 'cleaning')");
	is($out, 'done', 'gw_step: and the operation goes on after the commit') or diag($err);
}
# a blocking call waits for it as before
{
	setup('gb', 0);
	my $holder = $n1->background_psql('postgres', on_error_stop => 1);
	$holder->query_safe('BEGIN');
	$holder->query_safe('GRANT SELECT ON public.gb TO rd');
	my $run = background(distribute('gb'));
	ok($n1->poll_query_until('postgres', 'SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)'), 'blocking: waits');
	sleep(5);
	$holder->query_safe('COMMIT');
	$holder->quit;
	$run->{h}->finish;
	unlike($run->{err}, qr/ERROR/, 'blocking: and is done after the commit') or diag($run->{err});
	is(q1("SELECT has_table_privilege('rd', 'public.gb', 'SELECT')"), 't', 'blocking: with the privilege');
}
# the lock_timeout of the session is what it was
{
	setup('glt', 1);
	my $holder = $n1->background_psql('postgres', on_error_stop => 1);
	$holder->query_safe('BEGIN');
	$holder->query_safe('GRANT SELECT ON public.glt TO rd');
	my $run = background("SET lock_timeout = '7s'", "SET kingres_shard.rebuild_switch_timeout = '4ms'", "SET kingres_shard.rebuild_lock_timeout = '30s'",
		"BEGIN; SELECT kingres.internal_lock_definition('public.glt', true); SHOW lock_timeout; COMMIT");
	ok($n1->poll_query_until('postgres', "SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event = 'transactionid')"), 'the queued wait');
	$holder->query_safe('COMMIT');
	$holder->quit;
	$run->{h}->finish;
	like($run->{out}, qr/^7s$/m, 'the lock_timeout is restored') or diag($run->{err});
}

# ---- only the old tables of the operation are looked at, with their partitions, on every node
q1('CREATE TABLE kingres.leftover_x (id int PRIMARY KEY); CREATE PUBLICATION leftpub FOR TABLE kingres.leftover_x');
setup('unrel', 0);
($rc, $out, $err) = run_sql($n1, $change{odist} =~ s/\@T/unrel/r);
is($rc, 0, 'a published table that is not of the operation does not stop it') or diag($err);
($rc, $out, $err) = run_sql($n1, $change{oalter} =~ s/\@T/unrel/r);
is($rc, 0, 'nor an operation on a distributed table') or diag($err);
q1('DROP PUBLICATION leftpub; DROP TABLE kingres.leftover_x');
for my $c ([ 'pp_local', $n1, '_b0000', 1 ], [ 'pp_remote', $n2, '', 2 ])
{
	my ($t, $node, $suffix, $id) = @$c;
	setup($t, 1);
	$suffix = '_' . (split /_/, $node->safe_psql('postgres', "SELECT inhrelid::regclass FROM pg_inherits WHERE inhparent = 'public.$t'::regclass ORDER BY 1 LIMIT 1"))[-1] if $suffix;
	my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_$t";
	append_to_file($gate, 'x');
	my $run = background("SET kingres_shard.fault_injection = 'rebuild_after_copy:wait:$gate'", $change{oalter} =~ s/\@T/$t/r);
	ok(wait_for_fault_file("$gate.reached", 60), "$t: held after the copy");
	$node->safe_psql('postgres', "ALTER PUBLICATION userpub ADD TABLE public.$t$suffix");
	unlink $gate;
	$run->{h}->finish;
	like($run->{err}, qr/publication userpub publishes the old table of "$t" \(or a partition of it\) on node $id/, "$t: the switch stops");
	like($run->{err}, qr/HINT: .*start the operation again/, "$t: and says what to do");
	is(q1("SELECT phase FROM kingres.table_operation ORDER BY op_id DESC LIMIT 1"), 'failed', "$t: the operation has failed");
}
# an operation that is run step by step stays, and goes on once the table is out of the publication
{
	setup('ps_step', 1);
	my $id = q1("SELECT kingres.begin_table_operation('alter', 'public.ps_step', '{\"bucket_count\": 3}')");
	q1('ALTER PUBLICATION userpub ADD TABLE public.ps_step');
	($rc, $out, $err) = run_sql($n1, "SELECT kingres.table_operation_advance($id, 'cleaning')");
	like($err, qr/publication userpub publishes the old table/, 'the step by step operation stops');
	q1('ALTER PUBLICATION userpub DROP TABLE public.ps_step');
	($rc, $out, $err) = run_sql($n1, "SELECT kingres.table_operation_advance($id, 'cleaning')");
	is($out, 'done', 'and is finished by advancing it again') or diag($err);
}
done_testing();
