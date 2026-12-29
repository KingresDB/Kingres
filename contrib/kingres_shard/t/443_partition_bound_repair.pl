# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# kingres_shard 0.16: the catalog of user partitions holds the bound that the
# leaves have.  A cluster at 0.15 whose partitions were made with a day-first
# DateStyle (the catalog holds '01.11.2020', which a time partition policy read
# as January 11 and dropped with its rows) is updated: the policy drops nothing
# whose bound is not verified, check_cluster() reports it, and
# repair_partition_bounds() writes what every node agrees on and leaves the
# rest.  Also: a schema distributed and checked under German, and a bucket move
# of a table with a deferrable key, which would make UPDATE fail, is refused.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_node run_sql);

my @nodes = map { make_node("rp$_", logical => 1) } (1 .. 3);
my ($n1, $n2, $n3) = @nodes;
foreach my $node (@nodes)
{
	$node->safe_psql('postgres', "CREATE EXTENSION kingres_shard VERSION '0.15'");
	$node->safe_psql('postgres', 'CREATE EXTENSION kingres_timepart');
	# A daily policy over years of partitions: room for its budget.
	$node->safe_psql('postgres', 'ALTER SYSTEM SET kingres_shard.max_partition_leaves = 100000');
	$node->reload;
}
$n1->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n1->host, $n1->port));
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n2->host, $n2->port));
my $german = "SET datestyle = 'German, DMY';\n";

sub sql
{
	my ($text) = @_;
	my ($rc, $out, $err) = run_sql($n1, $text);
	is($rc, 0, (split /\n/, $text =~ s/^\s+//r)[0]) or diag($err);
	return $out;
}

sub says_version
{
	my ($v) = @_;
	$_->safe_psql('postgres', "UPDATE pg_extension SET extversion = '$v' WHERE extname = 'kingres_shard'") for ($n1, $n2);
}

# The library of this release distributes a table only at its own version: the
# table is made while the nodes say so, the partitions by the SQL of 0.15.
says_version('0.16');
sql(q{CREATE TABLE public.tp (id int, d date NOT NULL, PRIMARY KEY (id, d)) PARTITION BY RANGE (d);
	SELECT kingres.create_distributed_table('public.tp', 'id', bucket_count => 4)});
says_version('0.15');
sql(q{	SELECT kingres.create_partition('public.tp', 'tp_old', 'FROM (''2019-03-01'') TO (''2019-03-02'')')});
sql($german . q{SELECT kingres.create_partition('public.tp', 'tp_nov', 'FROM (''01.11.2020'') TO (''01.12.2020'')')});
sql($german . q{SELECT kingres.create_partition('public.tp', 'tp_oct', 'FROM (''01.10.2020'') TO (''01.11.2020'')')});
says_version('0.16');
sql(q{INSERT INTO public.tp SELECT g, date '2020-11-15' FROM generate_series(1, 100) g});
says_version('0.15');

# What 0.6.0 left behind for tp_oct: the leaves of node 2 have day and month swapped.
my $leaves = $n2->safe_psql('postgres',
	"SELECT substring(relname from '[0-9]{4}\$') FROM pg_class WHERE relname ~ '^tp_oct_b' AND relkind = 'r'");
my @buckets = split /\n/, $leaves;
ok(@buckets > 0, 'node 2 holds leaves');
foreach my $b (@buckets)
{
	$n2->safe_psql('postgres', qq{
		SET kingres_shard.enable_routing = off;
		ALTER TABLE public.tp_b$b DETACH PARTITION public.tp_oct_b$b;
		ALTER TABLE public.tp_b$b ATTACH PARTITION public.tp_oct_b$b FOR VALUES FROM ('2020-01-10') TO ('2020-01-11')});
}
like($n1->safe_psql('postgres', "SELECT bound FROM kingres.dist_partition WHERE partition_name = 'tp_nov'"),
	qr/01\.11\.2020/, '0.15 kept the text that the user wrote');

# A retention that keeps everything from June 2020 on, whatever today is.
my $keep = $n1->safe_psql('postgres', "SELECT (current_date - date '2020-06-01') || ' days'");
# The rows that the two nodes hold, each read by itself (nodes at two versions do not read for each other).
my $rows = sub {
	my $sum = 0;
	$sum += $_->safe_psql('postgres', "SET kingres_shard.enable_routing = off;\nSELECT count(*) FROM public.tp") for ($n1, $n2);
	return "$sum";
};
my $has = sub {
	$n1->safe_psql('postgres', "SELECT string_agg(partition_name, ',' ORDER BY partition_name::text) FROM kingres.dist_partition WHERE partition_name ~ '^tp_(old|nov|oct)\$'");
};
my $policy = sub {
	my ($rc, $out, $err) = run_sql($n1, q{CALL kingres.timepart_run('public.tp', phases => '{retire}')});
	return $n1->safe_psql('postgres', q{SELECT string_agg(partition_name || ' ' || state || ' ' || coalesce(detail, ''), E'\n')
		FROM kingres.timepart_run_action WHERE kind = 'drop'
		 AND run_id = (SELECT max(run_id) FROM kingres.timepart_run_action)}) . "\n$err";
};

# Mixed: the map group primary is at 0.16, the other node is not.
$n1->safe_psql('postgres', 'ALTER EXTENSION kingres_shard UPDATE');
sql(qq{SELECT kingres.timepart_set_policy('public.tp', '1 day', create_ahead => '1 day', retention => '$keep')});
$policy->();
is($rows->(), '100', 'mixed versions: the policy dropped no row');
is($has->(), 'tp_nov,tp_oct,tp_old', 'mixed versions: nothing was dropped');
my ($rc, $out, $err) = run_sql($n1, 'SELECT * FROM kingres.repair_partition_bounds()');
isnt($rc, 0, 'mixed versions: the repair is refused');

# Every node at 0.16, before the repair.
$_->safe_psql('postgres', 'ALTER EXTENSION kingres_shard UPDATE') for ($n2, $n3);
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n3->host, $n3->port));
my $findings = q{SELECT object || ' ' || detail FROM kingres.check_cluster() WHERE check_name = 'dist_partition_bound' ORDER BY 1};
my $found = $n1->safe_psql('postgres', $findings);
like($found, qr/tp_nov .*repair_partition_bounds/, 'check_cluster names the text that differs from the leaves');
like($found, qr/tp_oct the leaves differ between nodes: .*node 2 has FROM \('2020-01-10'\)/, 'and the leaves that differ, with the nodes');
unlike($found, qr/tp_old/, 'not the partition that was right');
# The check looks at the caller in PG_CONTEXT, whose words are translated: with KINGRES_TEST_LC_MESSAGES set to a locale that the
# server has messages for (a build with NLS), the retention steps run with translated ones.
if (my $lc = $ENV{KINGRES_TEST_LC_MESSAGES})
{
	$n1->safe_psql('postgres', "ALTER SYSTEM SET lc_messages = '$lc'");
	$n1->reload;
	my (undef, undef, $context) = run_sql($n1, "DO \$\$ BEGIN PERFORM 1/0; END \$\$");
	diag("the context of the server: $context");
	unlike($context, qr/PL\/pgSQL function /, 'the context of the server is translated');
}
# Run by a person, drop_old_time_partitions() reads the same text of the catalog.
($rc, $out, $err) = run_sql($n1, "SELECT kingres.drop_old_time_partitions('public.tp', now() - interval '$keep')");
isnt($rc, 0, 'drop_old_time_partitions() is refused');
like($err, qr/partition_bound_unverified/, 'for the unverified bound');
diag($err) if $ENV{KINGRES_TEST_LC_MESSAGES};
is($rows->(), '100', 'and no row was dropped by it');
# The claim of a conversion, which the columnar step of a policy takes, looks at the same text.
($rc, $out, $err) = run_sql($n1, q{SELECT kingres.begin_leaf_conversion('public.tp', 'tp_oct')});
like($err, qr/partition_bound_unverified/, 'no leaf of an unverified partition is converted');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.table_operation WHERE kind = 'convert_leaf'}), '0', 'and no claim is left');
my $said = $policy->();
like($said, qr/tp_nov failed .*partition_bound_unverified/, 'the policy says why it does not drop tp_nov');
is($rows->(), '100', 'before the repair: no row was dropped');
is($has->(), 'tp_nov,tp_oct', 'before the repair: the verified old partition was dropped, the others not');

# The repair.
($rc, $out, $err) = run_sql($n1, 'SELECT partition_name, result FROM kingres.repair_partition_bounds() ORDER BY 1');
is($rc, 0, 'the repair runs') or diag($err);
is($out, "tp_nov|repaired\ntp_oct|left", 'one repaired, one left');
like($err, qr/tp_oct.*left as it is/, 'with a warning');
is($n1->safe_psql('postgres', "SELECT bound FROM kingres.dist_partition WHERE partition_name = 'tp_nov'"),
	"FROM ('2020-11-01') TO ('2020-12-01')", 'the bound of the leaves is in the catalog');
$found = $n1->safe_psql('postgres', $findings);
unlike($found, qr/tp_nov/, 'the repaired partition is not reported any more');
like($found, qr/tp_oct/, 'the other one is');
$said = $policy->();
unlike($said, qr/tp_nov/, 'after the repair the policy leaves tp_nov alone: it is inside the retention');
like($said, qr/tp_oct failed .*partition_bound_unverified/, 'and refuses tp_oct');
is($rows->(), '100', 'after the repair: no row was dropped');

if ($ENV{KINGRES_TEST_LC_MESSAGES})
{
	$n1->safe_psql('postgres', 'ALTER SYSTEM RESET lc_messages');
	$n1->reload;
}

# A person can still drop the partition by name, also from a function, and in a table whose name is like one of the policy functions.
sql(q{SELECT kingres.drop_partition('public.tp', 'tp_oct')});
sql(q{CREATE TABLE public.timepart_log (id int, d date NOT NULL, PRIMARY KEY (id, d)) PARTITION BY RANGE (d);
	SELECT kingres.create_distributed_table('public.timepart_log', 'id', bucket_count => 3);
	SELECT kingres.create_partition('public.timepart_log', 'timepart_log_a', 'FROM (''2020-01-01'') TO (''2020-02-01'')')});
$n1->safe_psql('postgres', "UPDATE kingres.dist_partition SET bound = 'FROM (''01.01.2020'') TO (''01.02.2020'')' WHERE partition_name = 'timepart_log_a'");
sql(q{DO $$ BEGIN PERFORM kingres.drop_partition('public.timepart_log', 'timepart_log_a'); END $$});

# A new partition under German holds the bound in ISO form, whatever node holds it.
sql($german . "SET timezone = 'Asia/Tehran';\n" . q{CREATE TABLE public.tz (id int, t timestamptz NOT NULL, PRIMARY KEY (id, t)) PARTITION BY RANGE (t);
	SELECT kingres.create_distributed_table('public.tz', 'id', bucket_count => 4);
	SELECT kingres.create_partition('public.tz', 'tz_a', 'FROM (''01.11.2020 03:30'') TO (''01.12.2020 03:30'')')});
is($n1->safe_psql('postgres', "SELECT bound FROM kingres.dist_partition WHERE partition_name = 'tz_a'"),
	"FROM ('2020-11-01 00:00:00+00') TO ('2020-12-01 00:00:00+00')", 'timestamptz: written in UTC');

# A distributed schema, and check_cluster, under German.
sql($german . q{CREATE SCHEMA s; CREATE TABLE s.t (id int PRIMARY KEY, d date DEFAULT '2026-02-01', c date CHECK (c > '01.02.2020'));
	SELECT kingres.set_sharding_mode('both');
	SELECT kingres.distribute_schema('s')});
is($n1->safe_psql('postgres', "SET datestyle = 'German, DMY';\nSELECT check_name || ' ' || object FROM kingres.check_cluster()"),
	'', 'check_cluster under German finds nothing on a healthy cluster');

# The query of the CHANGELOG: nothing differs, with a node that holds no bucket.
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
$n1->safe_psql('postgres', q{CREATE TABLE public.h (id int PRIMARY KEY, d date DEFAULT '2026-02-01' CHECK (d > '2000-01-01'));
	CREATE INDEX h_part ON public.h (id) WHERE d > '2000-01-01';
	CREATE INDEX h_expr ON public.h ((d + 1));
	SELECT kingres.create_distributed_table('public.h', 'id', bucket_count => 4)});
is($n2->safe_psql('postgres', $find), $n1->safe_psql('postgres', $find), 'the query: node 2 as node 1');
is($n3->safe_psql('postgres', $find), $n1->safe_psql('postgres', $find), 'the query: the node without buckets as node 1');

# A deferrable key is no replica identity.
sql(q{CREATE TABLE public.dk (id int PRIMARY KEY DEFERRABLE, v int);
	SELECT kingres.create_distributed_table('public.dk', 'id', bucket_count => 5);
	INSERT INTO public.dk VALUES (1, 0)});
my $colo = $n1->safe_psql('postgres', "SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.dk'::regclass");
my $bucket = $n1->safe_psql('postgres', "SELECT kingres.bucket_for($colo, 1)");
my $target = $n1->safe_psql('postgres',
	"SELECT min(n.group_id) FROM kingres.node n WHERE n.group_id <> (SELECT group_id FROM kingres.bucket_map WHERE colocation_id = $colo AND bucket = $bucket)");
($rc, $out, $err) = run_sql($n1, "SELECT kingres.move_bucket($colo, $bucket, $target)");
isnt($rc, 0, 'the move of a table with a deferrable key is refused');
like($err, qr/deferrable primary key/, 'and says why');
sql('UPDATE public.dk SET v = 1 WHERE id = 1');

done_testing();
