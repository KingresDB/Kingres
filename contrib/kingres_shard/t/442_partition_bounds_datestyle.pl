# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# A partition bound that the user writes is read on every node as it is read on
# the node of the statement.  The connections between nodes read ISO, MDY: with
# a session that writes the day first, FROM ('01.03.2027') was March 1 on one
# node and January 3 on another, without an error, and an interval bound in the
# sql_standard style lost its sign on the hours.
# Covered: create_partition(), CREATE TABLE ... PARTITION OF, attach_partition()
# and ALTER TABLE ... ATTACH PARTITION; German, SQL and Postgres styles with
# DMY, set by session, database and server; range and list; date, timestamp,
# timestamptz and interval keys; inserts, a bucket move and add_node after it.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_node run_sql);

my @nodes = map { make_node("pb$_", logical => 1) } (1 .. 3);
my ($n1, $n2, $n3) = @nodes;
$n1->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');
$n1->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n1->host, $n1->port));
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n2->host, $n2->port));

# How each style writes a day of 2027 and a timestamp of it, the day first.
my %styles = (
	german => { style => 'German, DMY', sep => '.' },
	sql => { style => 'SQL, DMY', sep => '/' },
	postgres => { style => 'Postgres, DMY', sep => '-' });

my %expected;    # "partition|bound" of every partition that the test made
my @date_tables;

# Set the style for the statements that follow, by the session, the database or
# the server of node 1; returns the statements that the session starts with.
sub set_style
{
	my ($how, $style) = @_;
	$n1->safe_psql('postgres', 'ALTER DATABASE postgres RESET datestyle');
	$n1->safe_psql('postgres', 'ALTER SYSTEM RESET datestyle');
	$n1->safe_psql('postgres', "ALTER DATABASE postgres SET datestyle = '$style'") if $how eq 'database';
	$n1->safe_psql('postgres', "ALTER SYSTEM SET datestyle = '$style'") if $how eq 'server';
	$n1->reload;
	my $start = "SET timezone = 'UTC';\n";
	$start .= "SET datestyle = '$style';\n" if $how eq 'session';
	$n1->poll_query_until('postgres', 'SHOW datestyle', $style) or die "style not in force"
	  if $how ne 'session';
	return $start;
}

# A distributed table with four partitions, each made another way.  $bounds is
# a list of four [ text of the statement, bound as PostgreSQL writes it in ISO ].
sub make_partitions
{
	my ($start, $name, $by, $type, $bounds, $label) = @_;
	my @p = map { "${name}_$_" } qw(a b c d);
	my @text = map { $_->[0] } @$bounds;
	my @q = map { (my $x = $_) =~ s/'/''/g; $x } @text;
	$n1->safe_psql('postgres', qq{
		CREATE TABLE public.$name (id int, k $type, PRIMARY KEY (id, k)) PARTITION BY $by (k);
		SELECT kingres.create_distributed_table('public.$name', 'id', bucket_count => 4);
	});
	my ($rc, $out, $err) = run_sql($n1, $start . qq{
		SELECT kingres.create_partition('public.$name', '$p[0]', '$q[0]');
		CREATE TABLE public.$p[1] PARTITION OF public.$name FOR VALUES $text[1];
	});
	is($rc, 0, "$label: create_partition and PARTITION OF") or diag($err);
	foreach my $i (2, 3)
	{
		($rc, $out, $err) = run_sql($n1, $start . qq{
			SELECT kingres.create_partition('public.$name', '$p[$i]', '$q[$i]');
			SELECT kingres.detach_partition('public.$name', '$p[$i]');
		}
			  . ($i == 2
				? "SELECT kingres.attach_partition('public.$name', 'public.$p[$i]', '$q[$i]');"
				: "ALTER TABLE public.$name ATTACH PARTITION public.$p[$i] FOR VALUES $text[$i];"));
		is($rc, 0, "$label: " . ($i == 2 ? 'attach_partition' : 'ATTACH PARTITION')) or diag($err);
	}
	$expected{"$p[$_]|FOR VALUES $bounds->[$_][1]"} = 1 for (0 .. 3);
	return;
}

# The bounds of every leaf that a node holds, one line for every partition and
# bound, read in one form.
sub bounds
{
	my ($node) = @_;
	return $node->safe_psql('postgres', q{
		SET datestyle = 'ISO, MDY';
		SET intervalstyle = 'postgres';
		SET timezone = 'UTC';
		SELECT DISTINCT regexp_replace(c.relname, '_b[0-9]{4}$', '') AS part, pg_get_expr(c.relpartbound, c.oid)
		  FROM pg_class c
		 WHERE c.relkind = 'r' AND c.relispartition AND c.relname ~ '_[abcd]_b[0-9]{4}$'
		 ORDER BY 1, 2});
}

sub check_bounds
{
	my ($label, @on) = @_;
	my $want = join("\n", sort keys %expected);
	foreach my $node (@on)
	{
		my $got = join("\n", sort split(/\n/, bounds($node)));
		is($got, $want, "$label: the bounds on " . $node->name);
	}
}

# Range partitions of a date, in every style and every way to set it.  Every day
# is 12 or less: read the other way round, it is another day and no error.
foreach my $s (sort keys %styles)
{
	foreach my $how (qw(session database server))
	{
		my $sep = $styles{$s}{sep};
		my $start = set_style($how, $styles{$s}{style});
		my $name = "r_${s}_$how";
		my @bounds = map {
			[
				sprintf("FROM ('01${sep}%02d${sep}2027') TO ('01${sep}%02d${sep}2027')", $_, $_ + 1),
				sprintf("FROM ('2027-%02d-01') TO ('2027-%02d-01')", $_, $_ + 1)
			]
		} (3 .. 6);
		make_partitions($start, $name, 'RANGE', 'date', \@bounds, "$styles{$s}{style} by $how");
		push @date_tables, $name;
	}
}

# Lists, timestamps and intervals.
foreach my $s (sort keys %styles)
{
	my $sep = $styles{$s}{sep};
	my $start = set_style('session', $styles{$s}{style});
	my @list = map {
		[
			"IN ('01${sep}0$_${sep}2027', '02${sep}0$_${sep}2027')",
			"IN ('2027-0$_-01', '2027-0$_-02')"
		]
	} (3 .. 6);
	make_partitions($start, "l_$s", 'LIST', 'date', \@list, "$styles{$s}{style} list");
	foreach my $type (qw(timestamp timestamptz))
	{
		my $zone = $type eq 'timestamptz' ? '+00' : '';
		my @range = map {
			my $next = $_ + 1;
			[
				"FROM ('01${sep}0$_${sep}2027 12:30') TO ('01${sep}0$next${sep}2027 12:30')",
				"FROM ('2027-0$_-01 12:30:00$zone') TO ('2027-0$next-01 12:30:00$zone')"
			]
		} (3 .. 6);
		make_partitions($start, ($type eq 'timestamp' ? 'ts' : 'tz') . "_$s", 'RANGE', $type, \@range,
			"$styles{$s}{style} $type");
	}
}
my $start = set_style('session', 'German, DMY') . "SET intervalstyle = 'sql_standard';\n";
make_partitions(
	$start, 'iv', 'RANGE', 'interval',
	[
		[ "FROM ('-2 1:00:00') TO ('-1 1:00:00')", "FROM ('-2 days -01:00:00') TO ('-1 days -01:00:00')" ],
		[ "FROM ('-1 1:00:00') TO ('0')", "FROM ('-1 days -01:00:00') TO ('00:00:00')" ],
		[ "FROM ('0') TO ('1 2:00:00')", "FROM ('00:00:00') TO ('1 day 02:00:00')" ],
		[ "FROM ('1 2:00:00') TO ('2 0:00:00')", "FROM ('1 day 02:00:00') TO ('2 days')" ]
	],
	'sql_standard interval');

# The connection reads and writes as before after the statement, also after one
# that failed in a savepoint; inside it the dates are read in the order of the
# session and written in ISO.
my ($out, $err);
$n1->psql('postgres', q{
	SET datestyle = 'German, DMY';
	SET intervalstyle = 'sql_standard';
	BEGIN;
	SELECT kingres.internal_branch_exec(2, 'CREATE TABLE public.read_as AS SELECT ''01.03.2027''::date::text AS d');
	SELECT 'after: ' || kingres.internal_branch_scalar(2, 'SELECT current_setting(''datestyle'') || '' / '' || current_setting(''intervalstyle'')');
	SAVEPOINT a;
	SELECT kingres.internal_branch_exec(2, 'SELECT 1/0');
	ROLLBACK TO a;
	SELECT 'after error: ' || kingres.internal_branch_scalar(2, 'SELECT current_setting(''datestyle'') || '' / '' || current_setting(''intervalstyle'')');
	COMMIT;
}, stdout => \$out, stderr => \$err, on_error_stop => 0);
my $rc;
like($out, qr/^after: ISO, MDY \/ postgres$/m, 'the settings of the connection after a statement') or diag($err);
like($out, qr/^after error: ISO, MDY \/ postgres$/m, 'and after a statement that failed');
is($n2->safe_psql('postgres', 'SELECT d FROM public.read_as'), '2027-03-01',
	'the statement read the day first and wrote ISO');

# The query that the CHANGELOG gives to find tables made with other values: the nodes agree.
my $find = q{
		SET datestyle = 'ISO'; SET intervalstyle = 'postgres'; SET timezone = 'UTC';
		WITH RECURSIVE t(root, rel) AS (
		    SELECT d.relid::oid, d.relid::oid FROM kingres.dist_table d
		    UNION
		    SELECT t.root, i.inhrelid FROM t JOIN pg_inherits i ON i.inhparent = t.rel)
		SELECT DISTINCT t.root::regclass::text AS table_name, x.what, x.definition
		  FROM t CROSS JOIN LATERAL (
		        SELECT 'default of ' || a.attname AS what, pg_get_expr(f.adbin, f.adrelid) AS definition
		          FROM pg_attrdef f JOIN pg_attribute a ON a.attrelid = f.adrelid AND a.attnum = f.adnum
		         WHERE f.adrelid = t.rel
		        UNION ALL
		        SELECT 'constraint', pg_get_constraintdef(k.oid)
		          FROM pg_constraint k WHERE k.conrelid = t.rel AND k.contype IN ('c', 'x')
		        UNION ALL
		        SELECT 'index condition', pg_get_expr(y.indpred, y.indrelid)
		          FROM pg_index y WHERE y.indrelid = t.rel AND y.indpred IS NOT NULL
		        UNION ALL
		        SELECT 'index expression', pg_get_expr(y.indexprs, y.indrelid)
		          FROM pg_index y WHERE y.indrelid = t.rel AND y.indexprs IS NOT NULL) x
		 ORDER BY 1, 2, 3;
};
is($n2->safe_psql('postgres', $find), $n1->safe_psql('postgres', $find), 'the query of the CHANGELOG finds no difference');

check_bounds('made', $n1, $n2);

# A row for every partition of every date table, written through node 1.
my $insert = '';
foreach my $name (@date_tables)
{
	$insert .= "INSERT INTO public.$name SELECT g, date '2027-03-15' + (g % 4) * interval '1 month' FROM generate_series(1, 40) g;\n";
}
($rc, $out, $err) = run_sql($n1, $insert);
is($rc, 0, 'every row finds its partition on every node') or diag($err);
is($n1->safe_psql('postgres', "SELECT count(*) FROM public.$date_tables[0]"), '40', 'the rows are there');

# A bucket move of these tables (all are in one colocation group), and add_node
# afterwards with a move to the new node, with the day first in the database.
set_style('database', 'German, DMY');
$n1->safe_psql('postgres', "ALTER DATABASE postgres SET intervalstyle = 'sql_standard'");
my $colocation = $n1->safe_psql('postgres',
	"SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.iv'::regclass");

sub move_one
{
	my ($from, $to, $label) = @_;
	my $bucket = $n1->safe_psql('postgres', qq{
		SELECT min(m.bucket) FROM kingres.bucket_map m JOIN kingres.node n USING (group_id)
		 WHERE m.colocation_id = $colocation AND n.node_id = $from});
	my $group = $n1->safe_psql('postgres', "SELECT group_id FROM kingres.node WHERE node_id = $to");
	my ($rc, $out, $err) = run_sql($n1, "SELECT kingres.move_bucket($colocation, $bucket, $group)");
	is($rc, 0, $label) or diag($err);
}

move_one(1, 2, 'a bucket moves from node 1 to node 2');
check_bounds('moved', $n2);

$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n3->host, $n3->port));
my $new = $n1->safe_psql('postgres', 'SELECT max(node_id) FROM kingres.node');
move_one(1, $new, 'a bucket moves to the added node');
check_bounds('added', $n3);

is($n1->safe_psql('postgres', "SELECT count(*) FROM public.$date_tables[0]"), '40', 'the rows are there after the moves');

done_testing();
