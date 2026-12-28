# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/432_copy_as_owner.pl: every copy of rows that the extension makes into a table of a user runs as the owner of the table, as the index builds and the logical
# replication of PostgreSQL do (issue 124).  The function of an index expression, of a CHECK constraint and of a generated column raises an error for any other user.
# The function belongs to a superuser, so that the table can be distributed with it.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster make_node run_sql);

my %opt = (logical => 1, recovery_interval => 2);
my @nodes = make_cluster('own', 2, %opt);
my ($n1, $n2) = @nodes;
my $n3 = make_node('own3', %opt);

my $spy = q{
	CREATE ROLE own_u LOGIN;
	GRANT CREATE ON SCHEMA public TO own_u;
	CREATE FUNCTION public.f(int) RETURNS int IMMUTABLE LANGUAGE plpgsql AS
	'BEGIN IF current_user <> ''own_u'' THEN RAISE EXCEPTION ''not run as the owner of the table: %'', current_user; END IF; RETURN $1; END';
};
$_->safe_psql('postgres', $spy) for (@nodes, $n3);

sub ok_sql
{
	my ($node, $sql, $what) = @_;
	my ($rc, $out, $err) = run_sql($node, $sql);
	is($rc, 0, $what) or diag($err);
	return $out;
}

sub as_owner { return "SET ROLE own_u;\n$_[0]"; }

# the columns that evaluate the function when a row is written
my $columns = 'id int PRIMARY KEY, b int NOT NULL CHECK (public.f(b) IS NOT NULL), g int GENERATED ALWAYS AS (public.f(b)) STORED';

sub make_table
{
	my ($name) = @_;
	ok_sql($n1, as_owner("CREATE TABLE public.$name ($columns);\n"
			. "CREATE INDEX ${name}_f ON public.$name (public.f(b));\n"
			. "CREATE INDEX ${name}_p ON public.$name (b) WHERE public.f(b) > 0;\n"
			. "INSERT INTO public.$name (id, b) SELECT x, x FROM generate_series(1, 200) x"), "a table $name of the owner");
}

sub same_rows
{
	my ($name, $what) = @_;
	is($n1->safe_psql('postgres', "SELECT count(*), sum(b), sum(g) FROM public.$name"), '200|20100|20100', $what);
}

make_table('d');
ok_sql($n1, "SELECT kingres.create_distributed_table('public.d', 'id', bucket_count => 4)", 'distribute');
same_rows('d', 'the rows after the distribution');

make_table('r');
ok_sql($n1, "SELECT kingres.create_reference_table('public.r')", 'reference table');
same_rows('r', 'the rows of the reference table');

make_table('c');
ok_sql($n1, "SELECT kingres.create_distributed_table_concurrently('public.c', 'id', bucket_count => 4)", 'online distribution');
same_rows('c', 'the rows after the online distribution');
ok_sql($n1, "SELECT kingres.alter_distributed_table('public.c', bucket_count => 6, colocate_with => 'none')", 'rebuild');
same_rows('c', 'the rows after the rebuild');
ok_sql($n1, "SELECT kingres.undistribute_table('public.c')", 'undistribute');
same_rows('c', 'the rows after the undistribution');

# a table without a generated column, for the split
ok_sql($n1, as_owner("CREATE TABLE public.s (id int PRIMARY KEY, b int NOT NULL CHECK (public.f(b) IS NOT NULL));\n"
		. "CREATE INDEX s_f ON public.s (public.f(b));\n"
		. "INSERT INTO public.s (id, b) SELECT x, x FROM generate_series(1, 200) x"), 'a table s of the owner');
ok_sql($n1, "SELECT kingres.create_distributed_table('public.s', 'id', bucket_count => 5)", 'distribute s');
my $scol = $n1->safe_psql('postgres', q{SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.s'::regclass});

my $col = $n1->safe_psql('postgres', q{SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.d'::regclass});

sub bucket_of_group
{
	my ($group) = @_;
	return $n1->safe_psql('postgres', "SELECT min(bucket) FROM kingres.bucket_map WHERE colocation_id = $col AND group_id = $group");
}
my ($g1, $g2) = split /\n/, $n1->safe_psql('postgres', "SELECT DISTINCT group_id FROM kingres.bucket_map WHERE colocation_id = $col ORDER BY 1");
my $bucket = bucket_of_group($g1);
ok_sql($n1, "SELECT kingres.move_bucket($col, $bucket, $g2)", 'move of a bucket');
ok($n1->poll_query_until('postgres', q{SELECT phase IN ('cleaning', 'done') FROM kingres.bucket_move ORDER BY move_id DESC LIMIT 1}), 'the move has ended');
same_rows('d', 'the rows after the move');

$bucket = $n1->safe_psql('postgres', "SELECT min(bucket) FROM kingres.bucket_map WHERE colocation_id = $scol");
ok_sql($n1, "SELECT kingres.split_bucket($scol, $bucket, 2)", 'split of a bucket');
is($n1->safe_psql('postgres', 'SELECT count(*), sum(b) FROM public.s'), '200|20100', 'the rows after the split');

ok_sql($n1, "SELECT kingres.add_node('" . $n3->host . "', " . $n3->port . ')', 'a new node gets the reference table');
is($n3->safe_psql('postgres', 'SET kingres_shard.enable_routing = off; SELECT count(*), sum(g) FROM public.r'), '200|20100', 'the rows of the reference table on the new node');

for my $n (@nodes, $n3)
{
	is($n->safe_psql('postgres', q{SELECT coalesce(string_agg(c.relname, ',' ORDER BY c.relname), '') FROM pg_index i JOIN pg_class c ON c.oid = i.indrelid
			WHERE c.relnamespace = 'kingres'::regnamespace AND c.relowner = 10 AND (i.indexprs IS NOT NULL OR i.indpred IS NOT NULL)
			AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')}),
		'', 'no table that is left in the schema kingres has an index on an expression');
}

done_testing();
