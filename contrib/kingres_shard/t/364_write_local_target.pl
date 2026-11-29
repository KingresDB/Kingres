# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/364_write_local_target.pl
#
# UPDATE ... FROM and DELETE ... USING of a LOCAL table (one that exists on the node that runs the statement) that reads distributed tables
# (kingres_shard 0.10).  The target keeps its triggers and runs on this node; each distributed table that is read goes through a sub-select
# with OFFSET 0 and the distributed scan (the way of a MERGE into a local table, M6).  Checked against a single node, with a user trigger,
# an updatable ledger table (its capture trigger fires, the history grows, ledger_verify finds nothing wrong) and an append-only one (the
# block on modification stays).
#
#   A. rows: an UPDATE and a DELETE of a local table that read a distributed table, a reference table, a join of them, an aggregate
#   B. a trigger on the target fires once for each changed row, in the session that runs the statement
#   C. a ledger table as the target: the chain rules hold; an append-only ledger table still refuses
#   D. a concurrent writer of the local target: READ COMMITTED waits for the row lock and the statement (the fenced distributed scan is
#      re-run under EvalPlanQual) applies to the new version of the row; REPEATABLE READ fails with a serialization error

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql start_psql finish_psql);
use KingresShardCompare;

my $c = KingresShardCompare->new('wl', extra => "shared_preload_libraries = 'kingres_shard,kingres_ledger'\nkingres_ledger.block_interval = 0\n");
my @nodes = $c->nodes;
my $single = $c->single;
my $turn = 0;
sub q1 { my ($n, $sql) = @_; return $n->safe_psql('postgres', $sql); }

# the ledger extension on every node of the cluster and on the single node (its library is preloaded by the single node's default settings only when asked)
q1($_, q{CREATE EXTENSION kingres_ledger}) for @nodes;
my $have_ledger = 1;
{
	my $s = $single;
	$s->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_ledger'\nkingres_ledger.block_interval = 0\n");
	$s->restart;
	q1($s, q{CREATE EXTENSION kingres_ledger});
}

sub table { my ($create, $dist) = @_; $c->on_cluster($create . ($dist // '')); $c->on_single($create); }

table(q{CREATE TABLE public.d (id int PRIMARY KEY, v text, n int)},
	q{; SELECT kingres.create_distributed_table('public.d', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.r (k int PRIMARY KEY, label text)}, q{; SELECT kingres.create_reference_table('public.r')});
$c->on_both(q{INSERT INTO public.d SELECT g, 'd' || g, g % 7 FROM generate_series(1, 120) g});
$c->on_both(q{INSERT INTO public.r VALUES (0,'r0'),(1,'r1'),(2,'r2'),(3,'r3'),(4,'r4'),(5,'r5'),(6,'r6')});
# the local tables exist on the node that runs the statement (the origin is node 1 here) and on the single node
for my $sql (q{CREATE TABLE public.lt (id int PRIMARY KEY, v text, n int)},
			 q{INSERT INTO public.lt SELECT g, 'l' || g, 0 FROM generate_series(1, 150) g},
			 q{CREATE TABLE public.audit (id serial, what text, old_v text, new_v text)},
			 q{CREATE FUNCTION public.lt_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.audit (what, old_v, new_v) VALUES (TG_OP, OLD.v, NEW.v); RETURN COALESCE(NEW, OLD); END $$},
			 q{CREATE TABLE public.lu (id int PRIMARY KEY, v text)},
			 q{INSERT INTO public.lu SELECT g, 'u' || g FROM generate_series(1, 60) g},
			 q{CREATE TABLE public.la (id int PRIMARY KEY, v text)},
			 q{INSERT INTO public.la SELECT g, 'a' || g FROM generate_series(1, 20) g})
{
	q1($nodes[0], $sql);
	q1($single, $sql);
}

sub wr
{
	my ($name, $sql, @tables) = @_;
	my ($rs, $os, $es) = run_sql($single, $sql);
	my ($rd, $od, $ed) = run_sql($nodes[0], $sql);
	is($rs, 0, "$name: the single node runs the statement") or diag($es);
	is($rd, 0, "$name: the cluster runs the statement") or diag($ed);
	is(KingresShardCompare::normalize($od, 0), KingresShardCompare::normalize($os, 0), "$name: the RETURNING rows are the single node's");
	for my $t (@tables)
	{
		my ($r1, $o1, $e1) = run_sql($single, "COPY (SELECT * FROM $t ORDER BY 1) TO STDOUT");
		my ($r2, $o2, $e2) = run_sql($nodes[0], "COPY (SELECT * FROM $t ORDER BY 1) TO STDOUT");
		is($o2, $o1, "$name: $t holds the single node's rows");
	}
}

# ---------------------------------------------------------------------------
# A. rows
# ---------------------------------------------------------------------------
wr('a distributed table', q{UPDATE public.lt SET v = d.v, n = d.n FROM public.d WHERE lt.id = d.id AND d.n > 3}, 'public.lt');
wr('a distributed table, DELETE', q{DELETE FROM public.lt USING public.d WHERE lt.id = d.id AND d.n = 0}, 'public.lt');
wr('a distributed table and a reference table', q{UPDATE public.lt SET v = r.label FROM public.d, public.r WHERE lt.id = d.id AND r.k = d.n}, 'public.lt');
wr('an aggregate over a distributed table', q{UPDATE public.lt SET n = q.c FROM (SELECT n AS k, count(*) AS c FROM public.d GROUP BY n) q WHERE lt.id = q.k}, 'public.lt');
wr('a distributed table, a restriction on its key', q{UPDATE public.lt SET v = d.v FROM public.d WHERE lt.id = d.id AND d.id IN (3, 5, 7, 140)}, 'public.lt');
wr('RETURNING a column of the distributed table', q{UPDATE public.lt SET n = d.n + 100 FROM public.d WHERE lt.id = d.id AND d.id < 12 RETURNING lt.id, lt.n, d.v}, 'public.lt');
wr('DELETE ... RETURNING', q{DELETE FROM public.lt USING public.d WHERE lt.id = d.id AND d.id > 100 AND d.id < 110 RETURNING lt.id, d.n}, 'public.lt');
{
	my ($rd, $od, $ed) = run_sql($nodes[1], q{SET kingres_shard.enable_write_from = off; UPDATE public.lt SET n = d.n FROM public.d WHERE lt.id = d.id});
	isnt($rd, 0, 'with kingres_shard.enable_write_from off the statement is refused as in 0.9');
}

# ---------------------------------------------------------------------------
# B. a trigger
# ---------------------------------------------------------------------------
q1($_, q{CREATE TRIGGER lt_a AFTER UPDATE OR DELETE ON public.lt FOR EACH ROW EXECUTE FUNCTION public.lt_audit()}) for ($nodes[0], $single);
wr('a trigger on the target fires once for each changed row', q{UPDATE public.lt SET v = 'trg-' || d.v FROM public.d WHERE lt.id = d.id AND d.id BETWEEN 20 AND 30}, 'public.lt');
wr('... and for a delete', q{DELETE FROM public.lt USING public.d WHERE lt.id = d.id AND d.id BETWEEN 31 AND 35}, 'public.lt');
is(q1($nodes[0], q{SELECT count(*) FROM public.audit}), q1($single, q{SELECT count(*) FROM public.audit}), 'the audit table has the same number of rows as on the single node');
my $audit = q{SELECT string_agg(what || ':' || old_v || ':' || coalesce(new_v, ''), ',' ORDER BY what, old_v, new_v) FROM public.audit};
is(q1($nodes[0], $audit), q1($single, $audit), 'the trigger wrote the same rows as on the single node (the ids of the audit rows depend on the order of the changes)');

# ---------------------------------------------------------------------------
# C. ledger tables as the target
# ---------------------------------------------------------------------------
q1($_, q{SELECT kingres.ledger_enable('public.lu', 'updatable')}) for ($nodes[0], $single);
q1($_, q{SELECT kingres.ledger_enable('public.la', 'append_only')}) for ($nodes[0], $single);
my $hist = q1($nodes[0], q{SELECT history_relid::regclass::text FROM kingres.ledger_table WHERE relid = 'public.lu'::regclass});
my $hist_s = q1($single, q{SELECT history_relid::regclass::text FROM kingres.ledger_table WHERE relid = 'public.lu'::regclass});
my $before = q1($nodes[0], "SELECT count(*) FROM $hist");
my ($rd, $od, $ed) = run_sql($nodes[0], q{UPDATE public.lu SET v = 'ledger-' || d.v FROM public.d WHERE lu.id = d.id AND d.id <= 25});
is($rd, 0, 'C: an updatable ledger table is updated from a distributed table') or diag($ed);
my ($rs, $os, $es) = run_sql($single, q{UPDATE public.lu SET v = 'ledger-' || d.v FROM public.d WHERE lu.id = d.id AND d.id <= 25});
is(q1($nodes[0], "SELECT count(*) FROM $hist"), q1($single, "SELECT count(*) FROM $hist_s"), 'C: the history table has the single node\'s number of rows (the capture trigger fired once for each changed row)');
is(q1($nodes[0], q{SELECT string_agg(id || v, ',' ORDER BY id) FROM public.lu WHERE id <= 27}), q1($single, q{SELECT string_agg(id || v, ',' ORDER BY id) FROM public.lu WHERE id <= 27}), 'C: the rows are the single node\'s');
($rd, $od, $ed) = run_sql($nodes[0], q{DELETE FROM public.lu USING public.d WHERE lu.id = d.id AND d.id BETWEEN 50 AND 55});
is($rd, 0, 'C: DELETE ... USING on an updatable ledger table') or diag($ed);
run_sql($single, q{DELETE FROM public.lu USING public.d WHERE lu.id = d.id AND d.id BETWEEN 50 AND 55});
is(q1($nodes[0], "SELECT count(*) FROM $hist"), q1($single, "SELECT count(*) FROM $hist_s"), 'C: ... and the history again has the single node\'s rows');
{
	is(q1($nodes[0], q{SELECT count(*) FROM kingres.ledger_verify()}), 0, 'C: ledger_verify finds nothing wrong');
}
($rd, $od, $ed) = run_sql($nodes[0], q{UPDATE public.la SET v = 'x' || d.v FROM public.d WHERE la.id = d.id});
isnt($rd, 0, 'C: an append-only ledger table refuses the update of a statement that reads a distributed table');
like($ed, qr/./, '... with the message of the block on modification');
is(q1($nodes[0], q{SELECT count(*) FROM public.la WHERE v LIKE 'x%'}), 0, 'C: nothing was changed');

# ---------------------------------------------------------------------------
# D. a concurrent writer of the local target (the statement reads a distributed table through the fenced sub-select)
# ---------------------------------------------------------------------------
{
	for my $sql (q{CREATE TABLE public.lc (id int PRIMARY KEY, n int)},
				 q{INSERT INTO public.lc SELECT g, 0 FROM generate_series(1, 20) g})
	{
		q1($nodes[0], $sql);
		q1($single, $sql);
	}
	my $state = sub { return q1($_[0], q{SELECT string_agg(id || ':' || n, ',' ORDER BY id) FROM public.lc WHERE id <= 12}) };
	my $waiter = sub {
		my ($timeout, $nd) = @_;
		for (1 .. $timeout * 10)
		{
			return 1 if q1($nd, q{SELECT count(*) FROM pg_locks WHERE NOT granted}) > 0;
			select(undef, undef, undef, 0.1);
		}
		return 0;
	};

	# D1: READ COMMITTED: the second writer waits for the row lock, then applies its statement to the new version of the row
	for my $shape (['an UPDATE', q{UPDATE public.lc SET n = lc.n + d.n + 1 FROM public.d WHERE lc.id = d.id AND lc.id <= 12}],
				   ['a DELETE', q{DELETE FROM public.lc USING public.d WHERE lc.id = d.id AND lc.id <= 12 AND lc.n < 50}])
	{
		my ($sname, $stmt) = @$shape;
		my %st;
		for my $run ('cluster', 'single')
		{
			my $nd = $run eq 'cluster' ? $nodes[0] : $single;
			q1($nd, q{TRUNCATE public.lc; INSERT INTO public.lc SELECT g, 0 FROM generate_series(1, 20) g});
			my $holder = $nd->background_psql('postgres', on_error_stop => 0);
			$holder->query_safe('BEGIN');
			$holder->query_safe('UPDATE public.lc SET n = n + 100 WHERE id = 5');
			my $w = start_psql($nd, $stmt);
			ok($waiter->(60, $nd), "D1 $sname ($run): the writer waits for the row lock");
			$holder->query_safe('COMMIT');
			my ($o, $e) = finish_psql($w);
			is($e, '', "D1 $sname ($run): the writer finishes without an error");
			$holder->quit;
			$st{$run} = $state->($nd);
		}
		is($st{cluster}, $st{single}, "D1 $sname: READ COMMITTED gives the single node's rows (the statement saw the row that was updated meanwhile)");
	}

	# D2: REPEATABLE READ: the statement fails when the row it would change was changed after the snapshot
	for my $shape (['an UPDATE', q{UPDATE public.lc SET n = d.n FROM public.d WHERE lc.id = d.id AND lc.id = 5}],
				   ['a DELETE', q{DELETE FROM public.lc USING public.d WHERE lc.id = d.id AND lc.id = 5}])
	{
		my ($sname, $stmt) = @$shape;
		my %res;
		my %st;
		for my $run ('cluster', 'single')
		{
			my $nd = $run eq 'cluster' ? $nodes[0] : $single;
			q1($nd, q{TRUNCATE public.lc; INSERT INTO public.lc SELECT g, 0 FROM generate_series(1, 20) g});
			my $s = $nd->background_psql('postgres', on_error_stop => 0);
			$s->query_safe('BEGIN ISOLATION LEVEL REPEATABLE READ');
			$s->query_safe('SELECT count(*) FROM public.lc');
			q1($nd, q{UPDATE public.lc SET n = 55 WHERE id = 5});
			$s->{stderr} = '';
			$s->query($stmt);
			$res{$run} = $s->{stderr};
			$s->query('ROLLBACK');
			$s->quit;
			$st{$run} = $state->($nd);
		}
		like($res{single}, qr/could not serialize access due to concurrent update/, "D2 $sname: the single node fails the statement under REPEATABLE READ");
		like($res{cluster}, qr/could not serialize access due to concurrent update/, "D2 $sname: so does the cluster (a local target keeps the error of its own table)");
		is($st{cluster}, $st{single}, "D2 $sname: the rows are the single node's afterwards (the concurrent update stays)");
	}
}

done_testing();
