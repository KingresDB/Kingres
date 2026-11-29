# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/366_routing_types.pl
#
# The column that a table is routed by (a repartitioned join, or the read side of UPDATE ... FROM) need not have the type of the
# distribution column of the tables that stay: the group of a value is the group of the bucket that the hash of the VALUE gives in the
# placement of the tables that stay.  The answers must be the single node's under every plan profile:
#   A. an int8 column routed against an int4 distribution key, and the reverse, with values beyond 2^31, negative values, the limits of
#      int4, and values that would match if they were cut to 32 bits
#   B. numeric(10,2) against numeric (1.5 and 1.50 are one key)
#   C. text keys of different collations: the table is not routed by that column (sent whole, or the scan)
#   D. a NULL bigint key on a preserved table (it is kept once)
#   E. UPDATE ... FROM and DELETE ... USING routed by an int8 column of the read side against an int4 key, and the reverse

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresShardCompare;

my $c = KingresShardCompare->new('rty', extra => "kingres_shard.enable_repartition_join = force
kingres_shard.enable_partial_aggregation = on
");
my @nodes = $c->nodes;
my $single = $c->single;
my $turn = 0;

sub table { my ($create, $dist) = @_; $c->on_cluster($create . ($dist // '')); $c->on_single($create); }

sub plan_of
{
	my ($node, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, "EXPLAIN (COSTS OFF) $sql");
	return $rc == 0 ? $out : "ERROR: $err";
}

my @PLANS = ('pushed', { name => 'nopartial', settings => [ [ 'kingres_shard.enable_partial_aggregation', 'off' ] ] },
	{ name => 'norepartition', settings => [ [ 'kingres_shard.enable_repartition_join', 'off' ] ] }, 'scan');

# the statement is planned with the routed table (re), and the answers agree under every plan profile
sub eq_routed
{
	my ($name, $sql, $re) = @_;
	$c->compare($name, $sql, ordered => 0, plans => \@PLANS, profiles => 0, normalize => 1);
	my $p = plan_of($nodes[$turn++ % 3], $sql);
	like($p, $re, "$name: the plan") or diag($p);
}

# ---------------------------------------------------------------------------
# the tables
# ---------------------------------------------------------------------------
# group A: int4 keys; t4 and t4b stay, s8 (distributed by its own int4 id, with an int8 column k) is shipped
table(q{CREATE TABLE public.t4 (id int PRIMARY KEY, v int)}, q{; SELECT kingres.create_distributed_table('public.t4', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.t4b (id int PRIMARY KEY, w int)}, q{; SELECT kingres.create_distributed_table('public.t4b', 'id', colocate_with => 'public.t4')});
table(q{CREATE TABLE public.s8 (id int PRIMARY KEY, k bigint, z int)}, q{; SELECT kingres.create_distributed_table('public.s8', 'id', colocate_with => 'public.t4')});
table(q{CREATE TABLE public.s4 (id int PRIMARY KEY, k int, z int)}, q{; SELECT kingres.create_distributed_table('public.s4', 'id', colocate_with => 'public.t4')});
# group B: int8 keys
table(q{CREATE TABLE public.t8 (id bigint PRIMARY KEY, v int)}, q{; SELECT kingres.create_distributed_table('public.t8', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.t8b (id bigint PRIMARY KEY, w int)}, q{; SELECT kingres.create_distributed_table('public.t8b', 'id', colocate_with => 'public.t8')});
$c->on_both(q{INSERT INTO public.t4 SELECT g, g * 10 FROM generate_series(-20, 40) g});
$c->on_both(q{INSERT INTO public.t4 VALUES (-2147483648, 1), (2147483647, 2)});
$c->on_both(q{INSERT INTO public.t4b SELECT g, g + 1 FROM generate_series(-20, 40) g WHERE g % 3 <> 0});
$c->on_both(q{INSERT INTO public.t4b VALUES (-2147483648, 3), (2147483647, 4)});
# k: matches, negatives, beyond 2^31 (4294967297 = 2^32 + 1 would be 1 if it were cut to 32 bits), NULL, duplicates, no match
$c->on_both(q{INSERT INTO public.s8 SELECT g, g % 45 - 20, g FROM generate_series(1, 150) g});
$c->on_both(q{INSERT INTO public.s8 VALUES (1001, 2147483649, 1), (1002, 4294967297, 2), (1003, -2147483649, 3), (1004, 3000000000, 4), (1005, NULL, 5),
	(1006, -4294967295, 6), (1007, 2147483647, 7), (1008, -2147483648, 8), (1009, 1, 9), (1010, 1, 10)});
$c->on_both(q{INSERT INTO public.t8 SELECT g, g * 10 FROM generate_series(-20, 40) g});
$c->on_both(q{INSERT INTO public.t8 VALUES (2147483649, 1), (4294967297, 2), (-2147483649, 3), (3000000000, 4), (2147483647, 5), (-2147483648, 6)});
$c->on_both(q{INSERT INTO public.t8b SELECT g, g + 1 FROM generate_series(-20, 40) g WHERE g % 4 <> 0});
$c->on_both(q{INSERT INTO public.t8b VALUES (2147483649, 7), (4294967297, 8), (2147483647, 9)});
$c->on_both(q{INSERT INTO public.s4 SELECT g, g % 47 - 22, g FROM generate_series(1, 150) g});
$c->on_both(q{INSERT INTO public.s4 VALUES (1001, 2147483647, 1), (1002, -2147483648, 2), (1003, NULL, 3), (1004, 1, 4)});
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});

# ---------------------------------------------------------------------------
# A. int8 against int4, and int4 against int8
# ---------------------------------------------------------------------------
eq_routed('int8 column routed by an int4 key',
	q{SELECT t4.id, t4b.w, s8.id, s8.z FROM public.t4 JOIN public.t4b ON t4b.id = t4.id JOIN public.s8 ON s8.k = t4.id}, qr/Repartition: s8 by k/);
eq_routed('int8 column routed by an int4 key, an aggregate',
	q{SELECT t4.id, count(*), sum(s8.z) FROM public.t4 JOIN public.t4b ON t4b.id = t4.id JOIN public.s8 ON s8.k = t4.id GROUP BY t4.id}, qr/Repartition: s8 by k/);
eq_routed('int8 column, the shipped table written first',
	q{SELECT s8.id, t4.v FROM public.s8 JOIN public.t4 ON t4.id = s8.k JOIN public.t4b ON t4b.id = t4.id WHERE s8.k < 0}, qr/Repartition: s8 by k/);
eq_routed('int4 column routed by an int8 key',
	q{SELECT t8.id, t8b.w, s4.id, s4.z FROM public.t8 JOIN public.t8b ON t8b.id = t8.id JOIN public.s4 ON s4.k = t8.id}, qr/Repartition: s4 by k/);
eq_routed('int4 column routed by an int8 key, a negative range',
	q{SELECT t8.id, s4.id FROM public.t8 JOIN public.t8b ON t8b.id = t8.id JOIN public.s4 ON s4.k = t8.id WHERE s4.k < 0}, qr/Repartition: s4 by k/);
eq_routed('int4 column routed by an int8 key, the limits of int4',
	q{SELECT s4.id, t8.v, t8b.w FROM public.s4 JOIN public.t8 ON t8.id = s4.k JOIN public.t8b ON t8b.id = t8.id WHERE s4.k IN (2147483647, -2147483648, 1)}, qr/Repartition: s4 by k/);

# ---------------------------------------------------------------------------
# B. numeric(10,2) against numeric
# ---------------------------------------------------------------------------
table(q{CREATE TABLE public.tn (id numeric PRIMARY KEY, v int)}, q{; SELECT kingres.create_distributed_table('public.tn', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.tnb (id numeric PRIMARY KEY, w int)}, q{; SELECT kingres.create_distributed_table('public.tnb', 'id', colocate_with => 'public.tn')});
table(q{CREATE TABLE public.sn (id int PRIMARY KEY, k numeric(10,2), z int)}, q{; SELECT kingres.create_distributed_table('public.sn', 'id', bucket_count => 12)});
$c->on_both(q{INSERT INTO public.tn VALUES (1.5, 1), (2.50, 2), (3, 3), (4.000, 4), (0.1, 5), (-1.25, 6), (1000000.5, 7)});
$c->on_both(q{INSERT INTO public.tnb VALUES (1.50, 1), (2.5, 2), (3.0, 3), (-1.25, 6), (1000000.50, 7)});
$c->on_both(q{INSERT INTO public.sn VALUES (1, 1.50, 1), (2, 1.5, 2), (3, 2.5, 3), (4, 2.50, 4), (5, 3.00, 5), (6, 4, 6), (7, NULL, 7), (8, 9.99, 8),
	(9, -1.25, 9), (10, 0.10, 10), (11, 1000000.50, 11), (12, 0.1, 12)});
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});
eq_routed('numeric(10,2) column routed by a numeric key (1.5 and 1.50 are one key)',
	q{SELECT tn.id, tnb.w, sn.id, sn.z FROM public.tn JOIN public.tnb ON tnb.id = tn.id JOIN public.sn ON sn.k = tn.id}, qr/Repartition: sn by k/);
eq_routed('numeric(10,2) column, an aggregate',
	q{SELECT tn.id, count(*), sum(sn.z) FROM public.tn JOIN public.tnb ON tnb.id = tn.id JOIN public.sn ON sn.k = tn.id GROUP BY tn.id}, qr/Repartition: sn by k/);

# ---------------------------------------------------------------------------
# C. text keys of different collations
# ---------------------------------------------------------------------------
table(q{CREATE TABLE public.tc (id text PRIMARY KEY, v int)}, q{; SELECT kingres.create_distributed_table('public.tc', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.tcb (id text PRIMARY KEY, w int)}, q{; SELECT kingres.create_distributed_table('public.tcb', 'id', colocate_with => 'public.tc')});
table(q{CREATE TABLE public.sc (id int PRIMARY KEY, k text COLLATE "C", z int)}, q{; SELECT kingres.create_distributed_table('public.sc', 'id', bucket_count => 12)});
$c->on_both(q{INSERT INTO public.tc SELECT 'k' || g, g FROM generate_series(1, 40) g});
$c->on_both(q{INSERT INTO public.tc VALUES ('Apple', 100), ('apple', 101), ('ZEBRA', 102), ('zebra', 103), ('Zzz', 104)});
$c->on_both(q{INSERT INTO public.tcb SELECT 'k' || g, g FROM generate_series(1, 40) g WHERE g % 2 = 0});
$c->on_both(q{INSERT INTO public.tcb VALUES ('Apple', 1), ('apple', 2), ('zebra', 3)});
$c->on_both(q{INSERT INTO public.sc SELECT g, 'k' || (g % 50), g FROM generate_series(1, 120) g});
$c->on_both(q{INSERT INTO public.sc VALUES (1001, 'Apple', 1), (1002, 'apple', 2), (1003, 'ZEBRA', 3), (1004, 'zebra', 4), (1005, NULL, 5)});
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});
{
	my $sql = q{SELECT tc.id, tcb.w, sc.id, sc.z FROM public.tc JOIN public.tcb ON tcb.id = tc.id JOIN public.sc ON sc.k = tc.id};
	$c->compare('text keys of two collations: the answers', $sql, ordered => 0, plans => \@PLANS, profiles => 0, normalize => 1);
	my $p = plan_of($nodes[0], $sql);
	unlike($p, qr/Repartition: sc by k/, 'text keys of two collations: the table is not routed by a column of another collation') or diag($p);
}

# ---------------------------------------------------------------------------
# D. a NULL bigint key on a preserved table
# ---------------------------------------------------------------------------
eq_routed('a preserved table with a NULL bigint key: LEFT JOIN',
	q{SELECT s8.id, s8.k, t4.id, t4b.w FROM public.s8 LEFT JOIN public.t4 ON t4.id = s8.k LEFT JOIN public.t4b ON t4b.id = t4.id}, qr/Repartition: s8 by k.*NULL keys kept/s);
eq_routed('a preserved table with a NULL bigint key: RIGHT JOIN',
	q{SELECT s8.id, s8.k, t4.id, t4b.w FROM public.t4 RIGHT JOIN public.s8 ON t4.id = s8.k LEFT JOIN public.t4b ON t4b.id = t4.id WHERE s8.id > 1000 OR s8.k IS NULL}, qr/Repartition: /);
eq_routed('a preserved table with a NULL bigint key: count the unmatched',
	q{SELECT count(*), count(t4.id), count(s8.k) FROM public.s8 LEFT JOIN public.t4 ON t4.id = s8.k LEFT JOIN public.t4b ON t4b.id = t4.id}, qr/Repartition: /);
eq_routed('a preserved int4 table with a NULL key against an int8 key',
	q{SELECT s4.id, s4.k, t8.id, t8b.w FROM public.s4 LEFT JOIN public.t8 ON t8.id = s4.k LEFT JOIN public.t8b ON t8b.id = t8.id}, qr/Repartition: s4 by k.*NULL keys kept/s);

# ---------------------------------------------------------------------------
# E. UPDATE ... FROM and DELETE ... USING routed by an int8 column against an int4 key, and the reverse
# ---------------------------------------------------------------------------
sub on_every { my ($sql) = @_; $c->on_every_node($sql); $c->on_single($sql); }
on_every(q{CREATE TABLE public.loc8 (bx bigint, y text)});
on_every(q{CREATE TABLE public.loc4 (x int, y text)});
foreach my $sql (
	q{INSERT INTO public.loc8 SELECT g, 'l' || g FROM generate_series(-25, 45) g},
	q{INSERT INTO public.loc8 VALUES (4294967297, 'wrap'), (2147483649, 'big'), (-2147483649, 'small'), (2147483647, 'max'), (-2147483648, 'min'), (NULL, 'nullkey')},
	q{INSERT INTO public.loc4 SELECT g, 'm' || g FROM generate_series(-25, 45) g},
	q{INSERT INTO public.loc4 VALUES (2147483647, 'max'), (-2147483648, 'min'), (NULL, 'nullkey'), (1, 'dup')})
{
	on_every($sql);
}

sub wr
{
	my ($name, $sql, $path, @tables) = @_;
	my $k = $turn++ % 3;
	like(plan_of($nodes[$k], $sql), qr/\Q$path\E/, "$name: planned as: $path (node " . ($k + 1) . ")");
	my ($rs, $os, $es) = run_sql($single, $sql);
	my ($rd, $od, $ed) = run_sql($nodes[$k], $sql);
	is($rs, 0, "$name: the single node runs the statement") or diag($es);
	is($rd, 0, "$name: the cluster runs the statement") or diag($ed);
	$c->compare_tables($_, order_by => 'id', name => "$name: $_") for @tables;
}
my $ROUTED = 'Pushed: UPDATE ... FROM / DELETE ... USING with a read side routed by the distribution key';
wr('an int4 target routed by an int8 column of a local table',
	q{UPDATE public.t4 SET v = length(loc8.y) FROM public.loc8 WHERE t4.id = loc8.bx}, $ROUTED, 'public.t4');
wr('an int4 target routed by an int8 expression of the read side (beyond 2^31 matches nothing)',
	q{UPDATE public.t4 SET v = v + 1000 FROM public.loc8 WHERE t4.id = loc8.bx + 0 AND loc8.bx > 1}, $ROUTED, 'public.t4');
wr('an int4 target, DELETE USING an int8 column',
	q{DELETE FROM public.t4 USING public.loc8 WHERE t4.id = loc8.bx AND loc8.y LIKE 'l-%'}, $ROUTED, 'public.t4');
wr('an int8 target routed by an int4 column of a local table (negative and the limits of int4)',
	q{UPDATE public.t8 SET v = length(loc4.y) FROM public.loc4 WHERE t8.id = loc4.x}, $ROUTED, 'public.t8');
wr('an int8 target, DELETE USING an int4 column',
	q{DELETE FROM public.t8 USING public.loc4 WHERE t8.id = loc4.x AND loc4.x < -10}, $ROUTED, 'public.t8');
wr('an int8 target routed by an int8 column (4294967297 is not 1)',
	q{UPDATE public.t8 SET v = -1 FROM public.loc8 WHERE t8.id = loc8.bx AND loc8.bx IN (4294967297, 1, 2147483649)}, $ROUTED, 'public.t8');

done_testing();
