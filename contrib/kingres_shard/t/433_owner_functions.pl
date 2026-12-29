# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/433_owner_functions.pl: functions that belong to the owner of a table, in indexes and domains, while the extension copies, moves and splits the table (issue
# 124): each raises an error for any other user.  Also a move of a table whose owner has revoked from itself what the copy writes with, and that has a trigger.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster make_node run_sql);

my %opt = (logical => 1, recovery_interval => 2);
my @nodes = make_cluster('fn', 2, %opt);
my ($n1, $n2) = @nodes;
my $n3 = make_node('fn3', %opt);

my $setup = q{
	CREATE ROLE own_u LOGIN;
	GRANT CREATE ON SCHEMA public TO own_u;
	SET ROLE own_u;
	CREATE FUNCTION public.fold(int) RETURNS boolean IMMUTABLE LANGUAGE plpgsql AS
	'BEGIN IF current_user <> ''own_u'' THEN RAISE EXCEPTION ''not run as its owner: %'', current_user; END IF; RETURN true; END';
	CREATE FUNCTION public.wrap(int) RETURNS boolean IMMUTABLE LANGUAGE sql AS 'SELECT public.fold($1)';
	CREATE DOMAIN public.dom AS int CHECK (public.fold(VALUE));
	CREATE TYPE public.ct AS (a public.dom);
};
$_->safe_psql('postgres', $setup) for (@nodes, $n3);

sub ok_sql
{
	my ($node, $sql, $what) = @_;
	my ($rc, $out, $err) = run_sql($node, $sql);
	is($rc, 0, $what) or diag($err);
	return $out;
}

sub as_owner { return "SET ROLE own_u;\n$_[0]"; }

sub wait_move
{
	return $n1->poll_query_until('postgres', q{SELECT phase IN ('cleaning', 'done') FROM kingres.bucket_move ORDER BY move_id DESC LIMIT 1});
}

sub coloc
{
	my ($name) = @_;
	return $n1->safe_psql('postgres', "SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.$name'::regclass");
}

# the first bucket of a colocation group and another group to move it to
sub move_one
{
	my ($col) = @_;
	my ($bucket, $group) = split /\|/, $n1->safe_psql('postgres',
		"SELECT m.bucket, (SELECT max(o.group_id) FROM kingres.bucket_map o WHERE o.colocation_id = $col AND o.group_id <> m.group_id) "
	  . "FROM kingres.bucket_map m WHERE m.colocation_id = $col ORDER BY 1 LIMIT 1");
	return "SELECT kingres.move_bucket($col, $bucket, $group)";
}

sub split_one
{
	my ($col) = @_;
	return "SELECT kingres.split_bucket($col, (SELECT max(bucket) FROM kingres.bucket_map WHERE colocation_id = $col), 2)";
}

sub count_of
{
	my ($name) = @_;
	return $n1->safe_psql('postgres', as_owner("SELECT count(*), sum(b) FROM public.$name"));
}

# ---- index predicates and expressions

ok_sql($n1, as_owner('CREATE TABLE public.d (id int PRIMARY KEY, b int); INSERT INTO public.d SELECT x, x FROM generate_series(1, 200) x'), 'a table d of the owner');
ok_sql($n1, "SELECT kingres.create_distributed_table('public.d', 'id', bucket_count => 4)", 'distribute d');
ok_sql($n1, as_owner('CREATE INDEX d_fold ON public.d (b) WHERE public.fold(1)'), 'a predicate with a constant call');
ok_sql($n1, as_owner('CREATE INDEX d_wrap ON public.d (b) WHERE public.wrap(2)'), 'the same through an SQL function');
ok_sql($n1, as_owner('CREATE INDEX d_expr ON public.d ((public.fold(3)), b)'), 'and in an expression');

ok_sql($n1, move_one(coloc('d')), 'move of a bucket');
ok(wait_move(), 'the move has ended');
is(count_of('d'), '200|20100', 'the rows after the move');
ok_sql($n1, split_one(coloc('d')), 'split of a bucket');
is(count_of('d'), '200|20100', 'the rows after the split');

# the functions of the other calls refuse to be part of a new copy of the table, or run as their owner
for my $call ("kingres.alter_distributed_table('public.d', bucket_count => 7, colocate_with => 'none')", "kingres.undistribute_table('public.d')")
{
	my ($rc, $out, $err) = run_sql($n1, "SELECT $call");
	ok($rc == 0 || $err !~ /not run as its owner/, "no function of the owner runs as another user: $call") or diag($err);
}

# ---- a reference table and a new node

ok_sql($n1, as_owner('CREATE TABLE public.r (id int PRIMARY KEY, b int); INSERT INTO public.r SELECT x, x FROM generate_series(1, 50) x'), 'a table r of the owner');
ok_sql($n1, "SELECT kingres.create_reference_table('public.r')", 'reference table');
ok_sql($n1, as_owner('CREATE INDEX r_fold ON public.r (b) WHERE public.fold(1)'), 'a predicate on the reference table');
ok_sql($n1, "SELECT kingres.add_node('" . $n3->host . "', " . $n3->port . ')', 'a new node');
is($n3->safe_psql('postgres', "SET kingres_shard.enable_routing = off;\n" . as_owner('SELECT count(*), sum(b) FROM public.r')), '50|1275', 'the rows on the new node');

# ---- tables that have the index before they are distributed: refused, or run as the owner

for my $how (
	[ 'e', "kingres.create_distributed_table('public.e', 'id', bucket_count => 4)" ],
	[ 'o', "kingres.create_distributed_table_concurrently('public.o', 'id', bucket_count => 4)" ],
	[ 'f', "kingres.create_reference_table('public.f')" ])
{
	my ($name, $call) = @$how;
	ok_sql($n1, as_owner("CREATE TABLE public.$name (id int PRIMARY KEY, b int); INSERT INTO public.$name SELECT x, x FROM generate_series(1, 50) x;\n"
			. "CREATE INDEX ${name}_fold ON public.$name (b) WHERE public.fold(1)"), "a table $name");
	my ($rc, $out, $err) = run_sql($n1, "SELECT $call");
	ok($rc == 0 || $err !~ /not run as its owner/, "no function of the owner runs as another user: $call") or diag($err);
}

# ---- several statements of internal_as_owner in one session

ok_sql($n1, as_owner('CREATE TABLE public.p (x int)'), 'a table p');
my $copy = q{SELECT kingres.internal_as_owner('public.p', $q$DELETE FROM public.p d USING unnest('{"(1)"}'::public.ct[]) AS u(k) WHERE false$q$)};
my ($rc, $out, $err) = run_sql($n1, "$copy;\n$copy;\n$copy;");
is($rc, 0, 'three statements with a literal of a domain in one session') or diag($err);

ok_sql($n1, q{SELECT kingres.internal_as_owner('public.p', 'INSERT INTO public.p SELECT unnest($1::int[])', ARRAY['{1,2}'])}, 'parameters of a statement');
is($n1->safe_psql('postgres', as_owner('SELECT sum(x) FROM public.p')), '3', 'were written');

($rc, $out, $err) = run_sql($n1, as_owner(q{SELECT kingres.internal_as_owner('public.p', 'SELECT 1')}));
like($err, qr/permission denied/, 'an ordinary role cannot call internal_as_owner');
($rc, $out, $err) = run_sql($n1, as_owner(q{SELECT kingres.internal_strip_expressions('public.p')}));
like($err, qr/permission denied/, 'nor internal_strip_expressions');

# ---- a move of a distributed schema: privileges that the owner revoked from itself, and a trigger that returns NULL

$n1->safe_psql('postgres', q{SELECT kingres.set_sharding_mode('both', true)});
$n1->safe_psql('postgres', 'SET kingres_shard.schema_placement_group = 1; CREATE SCHEMA ms AUTHORIZATION own_u');
my $home = $n1->safe_psql('postgres', 'SELECT group_id FROM kingres.node WHERE node_id = 1');
ok_sql($n1, as_owner('CREATE TABLE ms.m (id int PRIMARY KEY, b int); INSERT INTO ms.m SELECT x, x FROM generate_series(1, 200) x'), 'a table of the owner in it');
($rc, $out, $err) = run_sql($n1, as_owner(q{CREATE FUNCTION ms.no_row() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NULL; END';
	CREATE TRIGGER no_row BEFORE INSERT ON ms.m FOR EACH ROW EXECUTE FUNCTION ms.no_row()}));
note("trigger: rc=$rc $err");
($rc, $out, $err) = run_sql($n1, as_owner('ALTER TABLE ms.m ENABLE ROW LEVEL SECURITY; ALTER TABLE ms.m FORCE ROW LEVEL SECURITY; CREATE POLICY m_all ON ms.m USING (true) WITH CHECK (false)'));
like($err, qr/row-level security is not supported/, 'row level security is refused, so it cannot stand in the way of the copy');
ok_sql($n1, as_owner('REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON ms.m FROM own_u'), 'the owner takes privileges from itself');

my $state = q{SELECT concat_ws(' ', c.relforcerowsecurity, has_table_privilege('own_u', c.oid, 'INSERT')) FROM pg_class c WHERE c.oid = 'ms.m'::regclass};
my $before = $n2->safe_psql('postgres', $state);
note("state before the move: $before");
ok_sql($n1, "SET kingres_shard.node_timeout = 60; SELECT kingres.move_schema('ms', $home)", 'move of the schema');
ok(wait_move(), 'the move has ended');
is($n1->safe_psql('postgres', 'SELECT count(*), sum(b) FROM ms.m'), '200|20100', 'no row is lost');
ok($n1->poll_query_until('postgres', 'SELECT count(*) = 0 FROM kingres.move_grant'), 'what was granted for the move is taken back');
is($n1->safe_psql('postgres', $state), $before, 'privileges and row level security are as before on the new group');

done_testing();
