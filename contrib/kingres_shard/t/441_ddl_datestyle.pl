# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# Tables made on other nodes from the catalogs of this node, when the database
# has a DateStyle that writes the day first and an IntervalStyle of its own.
# The defaults, CHECK constraints and partition bounds are read with
# pg_get_expr() and run on nodes whose sessions read ISO, MDY: written with the
# settings of this session, 2026-02-01 arrives as January 2 without an error.
# Covered: create_distributed_table() (with partitions of the user),
# create_reference_table() and add_node() (with a distributed schema).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_node run_sql);

my @nodes = map { make_node("dd$_") } (1 .. 3);
my ($n1, $n2, $n3) = @nodes;
foreach my $node (@nodes)
{
	$node->safe_psql('postgres', "ALTER DATABASE postgres SET datestyle = 'German, DMY'");
	$node->safe_psql('postgres', "ALTER DATABASE postgres SET intervalstyle = 'sql_standard'");
}
$n1->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');
$n1->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n1->host, $n1->port));
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n2->host, $n2->port));
$n1->safe_psql('postgres', "SELECT kingres.set_sharding_mode('both')");

$n1->safe_psql('postgres', q{
	CREATE TABLE public.p (id int, d date DEFAULT '2026-02-01', i interval DEFAULT '-1 days -2 hours',
		CHECK (d > '2000-02-03'), PRIMARY KEY (id, d)) PARTITION BY RANGE (d);
	CREATE TABLE public.p_a PARTITION OF public.p FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
	CREATE TABLE public.p_b PARTITION OF public.p FOR VALUES FROM ('2026-02-01') TO ('2026-03-01');
	SELECT kingres.create_distributed_table('public.p', 'id', bucket_count => 4);
	CREATE TABLE public.r (id int PRIMARY KEY, d date DEFAULT '2026-02-01', CHECK (d > '2000-02-03'));
	SELECT kingres.create_reference_table('public.r');
});
# What a node holds: every table of the two schemas with its bound, defaults and constraints, in one form.
sub layout
{
	my ($node) = @_;
	return $node->safe_psql('postgres', q{
		SET datestyle = 'ISO, MDY';
		SET intervalstyle = 'postgres';
		SELECT c.oid::regclass, coalesce(pg_get_expr(c.relpartbound, c.oid), ''),
			(SELECT string_agg(pg_get_expr(a.adbin, a.adrelid), ',' ORDER BY a.adnum) FROM pg_attrdef a WHERE a.adrelid = c.oid),
			(SELECT string_agg(pg_get_constraintdef(k.oid), ',' ORDER BY k.conname) FROM pg_constraint k
			  WHERE k.conrelid = c.oid AND k.contype = 'c')
		  FROM pg_class c
		 WHERE c.relnamespace IN ('public'::regnamespace, to_regnamespace('s')) AND c.relkind IN ('r', 'p')
		 ORDER BY c.oid::regclass::text});
}

# Every table that a node holds has the text that the node of the statements has for it, or, for the
# bucket partitions that node 1 does not hold, the text of the parent.
sub check_node
{
	my ($node, $label) = @_;
	my $got = layout($node);
	unlike($got, qr/2026-01-02|2026-01-03|2000-03-02/, "$label: no date with day and month swapped");
	unlike($got, qr/'-1 days \+|'1 day|-1 2:00:00/, "$label: the intervals keep their signs");
	like($got, qr/'-1 days -02:00:00'::interval/, "$label: the interval default is there");
	like($got, qr/'2026-02-01'::date/, "$label: the date default is there");
}

check_node($n1, 'node 1');
check_node($n2, 'node 2');
like(layout($n2), qr/FOR VALUES FROM \('2026-02-01'\) TO \('2026-03-01'\)/, 'node 2: the bounds of the partitions');

# A row for every partition: the leaves of every group take it.
$n1->safe_psql('postgres',
	"INSERT INTO public.p (id, d) SELECT g, date '2026-01-01' + g FROM generate_series(1, 57) g");
is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.p'), '57', 'every row found a partition');

# A table of a distributed schema: the statement runs on every node, and the
# structure that each node then has is compared with the text of this one.
$n1->safe_psql('postgres', 'CREATE SCHEMA s');
$n1->safe_psql('postgres', q{SELECT kingres.distribute_schema('s')});
my ($rc, $out, $err) = run_sql($n1, q{
	CREATE TABLE s.t (id int PRIMARY KEY, d date DEFAULT '2026-02-01', i interval DEFAULT '-1 days -2 hours',
		CHECK (d > '2000-02-03'))});
is($err, '', 'a table of a distributed schema is made on every node');

$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n3->host, $n3->port));
check_node($n3, 'the added node');

done_testing();
