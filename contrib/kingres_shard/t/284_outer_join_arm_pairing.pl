# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/284_outer_join_arm_pairing.pl
#
# Release 0.1.1: a wrong answer of 0.1.0.  The ON clause of an outer join says which rows of the nullable arm match a row of the preserved
# arm; it does not pair the tables inside one arm with each other.  In
#
#   SELECT ... FROM (a CROSS JOIN b) LEFT JOIN c ON c.k = a.k AND c.k = b.k
#
# a and b (distributed tables of one colocation group, k their distribution key) have every pair of a row of a with a row of b, but a
# group only has the pairs of its own rows; 0.1.0 treated the two equalities of the ON clause as if they aligned a with b, pushed the
# statement and answered with too few rows (a count(*) of 14 for 36).  The analysis now refuses a pushdown for an outer join that has an
# arm with two or more distributed tables that no equality of the statement (outside this ON clause) puts in one key class, and the
# complete scan answers (ADR 0022).  It must not refuse a shape that 0.1.0 answered correctly.
#
#   A. the wrong shape, on every path that shares the analysis: a closed query (rows), a partial aggregation, join rows (a window above
#      the join); LEFT, RIGHT and FULL JOIN; every answer equals the single node's, the plan is the complete scan, and the refusal
#      says why (the DEBUG1 message of the planner)
#   B. the shapes that are still pushed and correct: the aligning equality is in WHERE, in the ON clause of an inner join read after the
#      outer join, in an inner join inside the arm, or in the ON clause of a join inside the arm; inner joins of the same tables

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresShardCompare;

# the test clusters of the suite start with the partial aggregation and the join rows off (KingresShardTest.pm); the product has them on
my $c = KingresShardCompare->new('oj', extra => "kingres_shard.enable_partial_aggregation = on
kingres_shard.enable_pushdown_join = on
");
my ($n1, $n2, $n3) = $c->nodes;
my @nodes = ($n1, $n2, $n3);

sub table { my ($create, $dist) = @_; $c->on_cluster($create . ($dist // '')); $c->on_single($create); }

sub plan_of
{
	my ($node, $sql, $pre) = @_;
	my ($rc, $out, $err) = run_sql($node, ($pre // '') . "EXPLAIN (COSTS OFF) $sql");
	return $rc == 0 ? $out : "ERROR: $err";
}

sub run_sql_value
{
	my ($node, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, $sql);
	die "run_sql_value: $err" if $rc != 0;
	$out =~ s/\s+$//;
	return $out;
}

# Four tables of one colocation group, 300 rows each (so that the planner chooses the pushed plan where it can).  Every query that crosses
# two of them filters their keys, so that the cross product is small and its count is known (a.k <= 6 and b.k <= 6: 36 pairs).
table(q{CREATE TABLE public.a (k int PRIMARY KEY, x int)},
	q{; SELECT kingres.create_distributed_table('public.a', 'k', bucket_count => 12)});
table(q{CREATE TABLE public.b (k int PRIMARY KEY, y int)},
	q{; SELECT kingres.create_distributed_table('public.b', 'k', colocate_with => 'public.a')});
table(q{CREATE TABLE public.c (k int PRIMARY KEY, z int)},
	q{; SELECT kingres.create_distributed_table('public.c', 'k', colocate_with => 'public.a')});
table(q{CREATE TABLE public.d (k int PRIMARY KEY, w int)},
	q{; SELECT kingres.create_distributed_table('public.d', 'k', colocate_with => 'public.a')});
$c->on_both(q{INSERT INTO public.a SELECT g, g * 10 FROM generate_series(1, 300) g});
$c->on_both(q{INSERT INTO public.b SELECT g, g * 100 FROM generate_series(1, 300) g});
$c->on_both(q{INSERT INTO public.c SELECT g, g * 1000 FROM generate_series(1, 300, 2) g});
$c->on_both(q{INSERT INTO public.d SELECT g, g FROM generate_series(1, 300) g});
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});

# the defaults (closed query, partial aggregation, join rows), no partial aggregation (the closed query and join rows), the complete scan
my @PLANS = ('pushed', 'nopartial', 'scan');

# What the plan of a node says about a statement: pushed (a "Pushed:" line of the custom scan) or not.
sub pushed { my ($node, $sql, $pre) = @_; return plan_of($node, $sql, $pre) =~ /Pushed: /; }

# The DEBUG1 messages of the planner for a statement: the reason when the analysis refused to push it.
my $ARM = qr/no pushdown: an outer join has an arm with distributed tables that are not joined on their distribution keys inside the arm/;
sub debug_of
{
	my ($node, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, "SET client_min_messages = debug1; EXPLAIN (COSTS OFF) $sql");
	return $rc == 0 ? $err : "ERROR: $err";
}

# ---------------------------------------------------------------------------
# A. the wrong shape
# ---------------------------------------------------------------------------
my @wrong = (
	# a closed query: the rows of the join
	[ 'closed, rows, LEFT JOIN', q{SELECT a.k AS ak, b.k AS bk, c.k AS ck FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY 1, 2}, 1 ],
	[ 'closed, rows, a JOIN ON true', q{SELECT a.k AS ak, b.k AS bk, c.z FROM public.a JOIN public.b ON true LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY 1, 2}, 1 ],
	[ 'closed, rows, RIGHT JOIN', q{SELECT a.k AS ak, b.k AS bk, c.k AS ck FROM public.c RIGHT JOIN (public.a CROSS JOIN public.b) ON c.k = a.k AND c.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY 1, 2}, 1 ],
	[ 'closed, rows, FULL JOIN', q{SELECT a.k AS ak, b.k AS bk, c.k AS ck FROM (public.a CROSS JOIN public.b) FULL JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY 1, 2, 3}, 1 ],
	[ 'closed, rows, the nullable arm is the arm of c and d', q{SELECT a.k AS ak, c.k AS ck, d.k AS dk FROM public.a LEFT JOIN (public.c CROSS JOIN public.d) ON a.k = c.k AND a.k = d.k WHERE a.k <= 6 ORDER BY 1, 2, 3}, 1 ],
	# a second outer join whose ON clause equates its table with both keys again must not align the arm of the first one
	[ 'closed, rows, two outer joins that each equate both keys', q{SELECT a.k AS ak, b.k AS bk, c.k AS ck, d.k AS dk FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k LEFT JOIN public.d ON d.k = a.k AND d.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY 1, 2}, 1 ],
	[ 'partial aggregation, two outer joins that each equate both keys', q{SELECT count(*), count(c.k), count(d.k) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k LEFT JOIN public.d ON d.k = a.k AND d.k = b.k}, 0 ],
	# the key link split over three levels: the second ON clause links d to c and to b, c to a
	[ 'closed, rows, the key link split over three levels', q{SELECT a.k AS ak, b.k AS bk, c.k AS ck, d.k AS dk FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k LEFT JOIN public.d ON d.k = c.k AND d.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY 1, 2}, 1 ],
	[ 'partial aggregation, the key link split over three levels', q{SELECT count(*), count(d.k) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k LEFT JOIN public.d ON d.k = c.k AND d.k = b.k}, 0 ],
	# RIGHT and FULL versions of two outer joins
	[ 'closed, rows, two RIGHT JOINs', q{SELECT a.k AS ak, b.k AS bk, c.k AS ck, d.k AS dk FROM public.d RIGHT JOIN (public.c RIGHT JOIN (public.a CROSS JOIN public.b) ON c.k = a.k AND c.k = b.k) ON d.k = a.k AND d.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY 1, 2}, 1 ],
	[ 'partial aggregation, two FULL JOINs', q{SELECT count(*), count(c.k), count(d.k) FROM ((public.a CROSS JOIN public.b) FULL JOIN public.c ON c.k = a.k AND c.k = b.k) FULL JOIN public.d ON d.k = a.k AND d.k = b.k WHERE a.k <= 6 AND b.k <= 6}, 0 ],
	# a partial aggregation
	[ 'partial aggregation, count(*)', q{SELECT count(*) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
	[ 'partial aggregation, count of the matched', q{SELECT count(*), count(c.k), sum(a.x + b.y) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
	[ 'partial aggregation, grouped', q{SELECT a.k, count(*) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k GROUP BY a.k ORDER BY 1}, 1 ],
	[ 'partial aggregation, FULL JOIN', q{SELECT count(*) FROM (public.a CROSS JOIN public.b) FULL JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
	# join rows: a window, count(DISTINCT) or DISTINCT ON above the join
	[ 'join rows, a window', q{SELECT a.k, b.k AS bk, c.k AS ck, row_number() OVER (ORDER BY a.k, b.k) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 6 AND b.k <= 6}, 0 ],
	[ 'join rows, count(DISTINCT)', q{SELECT count(DISTINCT a.k || '-' || b.k) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
	[ 'join rows, DISTINCT ON', q{SELECT DISTINCT ON (b.k) b.k, a.k AS ak, c.z FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 6 AND b.k <= 6 ORDER BY b.k, a.k}, 1 ],
);
for my $q (@wrong)
{
	my ($name, $sql, $ordered) = @$q;
	$c->compare("wrong shape: $name", $sql, ordered => $ordered, plans => \@PLANS, profiles => 0, normalize => 1);
	for my $i (0 .. 2)
	{
		ok(!pushed($nodes[$i], $sql), "wrong shape: $name: node " . ($i + 1) . " does not push it (the complete scan answers)");
	}
	like(debug_of($n1, $sql), $ARM, "wrong shape: $name: the analysis refuses it, and says why");
}
{
	my $sql = q{SELECT count(*) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 6 AND b.k <= 6};
	is($c->on_single($sql), 36, 'the single node counts 36 pairs');
	for my $i (0 .. 2)
	{
		is($nodes[$i]->safe_psql('postgres', $sql), 36, 'node ' . ($i + 1) . ' counts 36, not the pairs of one group');
	}
	# the same statement under each of the switches: still 36 (the analysis is shared by every path)
	for my $set ('kingres_shard.enable_pushdown_join = off', 'kingres_shard.enable_partial_aggregation = off',
		'kingres_shard.enable_pushdown_closed = off', 'kingres_shard.enable_pushdown = off')
	{
		is(run_sql_value($n1, "SET $set; $sql"), 36, "36 with $set");
	}
	my $p = plan_of($n1, $sql);
	like($p, qr/Kingres Distributed Scan/, 'the plan is the complete scan (the rows come to this node)') or diag($p);
	unlike($p, qr/Kingres Fragment Scan/, '... not a fragment of the groups');
}

# ---------------------------------------------------------------------------
# B. shapes that the analysis still accepts, and correct.  A statement that returns the rows of the join (the closed query) is pushed
# whenever the analysis accepts it; for an aggregate or a window above the join the planner chooses by cost, so for those the test asserts
# that the analysis does not refuse them (no message of the arm) and that the answers are right on every plan.
# ---------------------------------------------------------------------------
my @pushed = (
	# the aligning equality is in WHERE (the analysis reads it after the outer join)
	[ 'WHERE a.k = b.k, rows', q{SELECT a.k AS ak, b.k AS bk, c.z FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k WHERE a.k = b.k AND a.k <= 40 ORDER BY 1, 2}, 1 ],
	[ 'WHERE a.k = b.k, count', q{SELECT count(*) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k WHERE a.k = b.k}, 0 ],
	[ 'WHERE a.k = b.k, both equalities in ON', q{SELECT count(*), count(c.k) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k = b.k}, 0 ],
	[ 'WHERE a.k = b.k, a window', q{SELECT a.k, c.z, row_number() OVER (ORDER BY a.k) FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k WHERE a.k = b.k}, 0 ],
	[ 'WHERE a.k = b.k, RIGHT JOIN', q{SELECT a.k AS ak, b.k AS bk, c.z FROM public.c RIGHT JOIN (public.a CROSS JOIN public.b) ON c.k = a.k WHERE a.k = b.k AND a.k <= 40 ORDER BY 1, 2}, 1 ],
	# the aligning equality is in the ON clause of an inner join above the outer join
	[ 'inner join above, ON d.k = a.k AND d.k = b.k', q{SELECT a.k AS ak, b.k AS bk, c.z, d.w FROM public.a CROSS JOIN public.b LEFT JOIN public.c ON c.k = a.k JOIN public.d ON d.k = a.k AND d.k = b.k WHERE a.k <= 40 ORDER BY 1, 2}, 1 ],
	# the arm is aligned inside: an inner join, or the ON clause of another outer join inside the arm
	[ 'inner join inside the arm', q{SELECT a.k AS ak, b.k AS bk, c.z FROM public.a JOIN public.b ON b.k = a.k LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 40 ORDER BY 1, 2}, 1 ],
	[ 'a chain of left joins', q{SELECT a.k AS ak, b.k AS bk, c.z FROM public.a LEFT JOIN public.b ON b.k = a.k LEFT JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 40 ORDER BY 1, 2}, 1 ],
	[ 'a chain of left joins, count', q{SELECT count(*), count(c.k) FROM public.a LEFT JOIN public.b ON b.k = a.k LEFT JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
	[ 'a chain of left joins, a window', q{SELECT a.k, c.z, row_number() OVER (ORDER BY a.k) FROM public.a LEFT JOIN public.b ON b.k = a.k LEFT JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
	[ 'a plain left join', q{SELECT a.k AS ak, c.z FROM public.a LEFT JOIN public.c ON c.k = a.k WHERE a.k <= 40 ORDER BY 1}, 1 ],
	# an arm that is an outer join pairing its own tables, under another LEFT JOIN; a nested LEFT JOIN on the key of the nullable table
	[ 'an arm that is an outer join pairing its tables', q{SELECT a.k AS ak, b.k AS bk, c.k AS ck, d.k AS dk FROM public.a LEFT JOIN public.c ON c.k = a.k LEFT JOIN public.b ON b.k = c.k LEFT JOIN public.d ON d.k = a.k AND d.k = b.k WHERE a.k <= 40 ORDER BY 1, 2}, 1 ],
	[ 'a nested LEFT JOIN on the key of the nullable table', q{SELECT a.k AS ak, c.k AS ck, d.k AS dk FROM public.a LEFT JOIN public.c ON c.k = a.k LEFT JOIN public.d ON d.k = c.k WHERE a.k <= 40 ORDER BY 1, 2}, 1 ],
	[ 'a nested LEFT JOIN, count', q{SELECT count(*), count(d.k) FROM public.a LEFT JOIN public.c ON c.k = a.k LEFT JOIN public.d ON d.k = c.k}, 0 ],
	# inner joins of the same tables (the ON clause of an inner join does pair the tables)
	[ 'inner join of the same tables, rows', q{SELECT a.k AS ak, b.k AS bk, c.z FROM public.a CROSS JOIN public.b JOIN public.c ON c.k = a.k AND c.k = b.k WHERE a.k <= 40 ORDER BY 1, 2}, 1 ],
	[ 'inner join of the same tables, count', q{SELECT count(*) FROM public.a CROSS JOIN public.b JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
	[ 'inner join of the same tables, a window', q{SELECT a.k, c.z, row_number() OVER (ORDER BY a.k) FROM public.a CROSS JOIN public.b JOIN public.c ON c.k = a.k AND c.k = b.k}, 0 ],
);
for my $q (@pushed)
{
	# the statements with an ORDER BY are the ones that return the rows of the join: pushed whenever the analysis accepts them
	my ($name, $sql, $ordered) = @$q;
	$c->compare("accepted: $name", $sql, ordered => $ordered, plans => \@PLANS, profiles => 0, normalize => 1);
	unlike(debug_of($n1, $sql), $ARM, "accepted: $name: the analysis does not refuse it");
	for my $i (0 .. 2)
	{
		ok(pushed($nodes[$i], $sql), "accepted: $name: node " . ($i + 1) . " pushes it") or diag(plan_of($nodes[$i], $sql));
	}
}


# ---------------------------------------------------------------------------
# C. nested outer joins whose ON clauses repeat each other's equalities.  A second outer join above the arm must not cover for the first:
#    (a CROSS JOIN b) LEFT JOIN e ON e.k = a.k AND e.k = b.k LEFT JOIN g ON g.k = a.k AND g.k = b.k is wrong when either ON clause is taken
#    to pair a with b.  Generated families (two joins above a cross join, an inner join inside an arm or above, three levels, with and
#    without WHERE a.k = b.k), row by row against the single node, under the plan profiles that push the join down and under the scan; keys
#    fall on different groups (14 consecutive keys in 12 buckets).
# ---------------------------------------------------------------------------
for my $t (qw(ka kb ke kg ki))
{
	table(qq{CREATE TABLE public.$t (id int PRIMARY KEY, v int)}, q{; SELECT kingres.create_distributed_table('public.} . $t . q{', 'id', colocate_with => 'public.a')});
}
$c->on_both(q{INSERT INTO public.ka SELECT g, g % 4 FROM generate_series(1, 14) g});
$c->on_both(q{INSERT INTO public.kb SELECT g, g % 3 FROM generate_series(1, 14) g});
$c->on_both(q{INSERT INTO public.ke SELECT g, g % 5 FROM generate_series(1, 14) g});
$c->on_both(q{INSERT INTO public.kg SELECT g, g % 2 FROM generate_series(3, 16) g});
$c->on_both(q{INSERT INTO public.ki SELECT g, g % 6 FROM generate_series(2, 12) g});
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});
{
	my @NP = ('pushed', 'scan',
		{ name => 'pushjoin', settings => [ [ 'kingres_shard.enable_pushdown_join', 'on' ], [ 'kingres_shard.enable_partial_aggregation', 'on' ] ] });
	my $review = q{SELECT ka.id, kb.id, ke.id, kg.id FROM public.ka CROSS JOIN public.kb LEFT JOIN public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id};
	$c->compare('two enclosing joins that repeat each other: the rows', $review, ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
	$c->compare('... and the count', q{SELECT count(*), count(ke.id), count(kg.id) FROM public.ka CROSS JOIN public.kb LEFT JOIN public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id},
		ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
	unlike(plan_of($nodes[0], $review), qr/Pushed: /, '... and no path is chosen for it');

	my @J = ('LEFT JOIN', 'RIGHT JOIN', 'FULL JOIN');
	my @sql;
	# A: two joins above a cross join
	my @on1 = ('ke.id = ka.id AND ke.id = kb.id', 'ke.id = ka.id', 'ke.id = kb.id');
	my @on2 = ('kg.id = ka.id AND kg.id = kb.id', 'kg.id = ka.id', 'kg.id = ke.id', 'kg.id = ka.id AND kg.id = ke.id');
	for my $j1 (@J) { for my $j2 (@J) { for my $o1 (@on1) { for my $o2 (@on2) { for my $w ('', ' WHERE ka.id = kb.id') {
		push @sql, [ 'A', "SELECT ka.id, kb.id, ke.id, kg.id FROM public.ka CROSS JOIN public.kb $j1 public.ke ON $o1 $j2 public.kg ON $o2$w" ];
	} } } } }
	# B: an inner join inside an arm, or above
	for my $j1 (@J) { for my $o1 ('ke.id = ka.id AND ke.id = kb.id', 'ke.id = ka.id', 'ki.id = ka.id AND ki.id = kb.id') { for my $w ('', ' WHERE ka.id = kb.id') {
		push @sql, [ 'B', "SELECT ka.id, kb.id, ke.id, ki.id FROM public.ka CROSS JOIN public.kb $j1 (public.ke JOIN public.ki ON ki.id = ke.id) ON $o1$w" ];
	} } }
	for my $j1 (@J) {
		push @sql, [ 'B', "SELECT ka.id, kb.id, ke.id, kg.id FROM public.ka CROSS JOIN public.kb $j1 public.ke ON ke.id = ka.id AND ke.id = kb.id JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id" ];
		push @sql, [ 'B', "SELECT ka.id, kb.id, ke.id, kg.id FROM (public.ka JOIN public.ki ON ki.id = ka.id) CROSS JOIN public.kb $j1 public.ke ON ke.id = ki.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id" ];
	}
	# C: three levels
	for my $j1 ('LEFT JOIN', 'FULL JOIN') { for my $j2 ('LEFT JOIN', 'FULL JOIN') { for my $j3 ('LEFT JOIN', 'FULL JOIN') {
		for my $o1 ('ke.id = ka.id AND ke.id = kb.id', 'ke.id = ka.id') { for my $o2 ('kg.id = ka.id AND kg.id = kb.id', 'kg.id = ke.id') { for my $o3 ('ki.id = ka.id AND ki.id = kb.id', 'ki.id = kg.id') {
			push @sql, [ 'C', "SELECT ka.id, kb.id, ke.id, kg.id, ki.id FROM public.ka CROSS JOIN public.kb $j1 public.ke ON $o1 $j2 public.kg ON $o2 $j3 public.ki ON $o3" ];
	} } } } } }
	# D: well-formed shapes (the arm is paired by an equality that holds for its rows): they are pushed, and agree
	my @good = (
		q{SELECT ka.id, kb.id, ke.id, kg.id FROM public.ka JOIN public.kb ON kb.id = ka.id LEFT JOIN public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id},
		q{SELECT ka.id, kb.id, ke.id, kg.id FROM public.ka CROSS JOIN public.kb LEFT JOIN public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id WHERE ka.id = kb.id},
		q{SELECT ka.id, kb.id, ke.id, kg.id FROM public.ka LEFT JOIN public.kb ON kb.id = ka.id LEFT JOIN public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id},
		q{SELECT ka.id, ke.id, kg.id FROM public.ka LEFT JOIN public.ke ON ke.id = ka.id LEFT JOIN public.kg ON kg.id = ke.id},
		q{SELECT ka.id, ke.id, ki.id FROM public.ka LEFT JOIN (public.ke JOIN public.ki ON ki.id = ke.id) ON ke.id = ka.id},
	);
	my $n = 0;
	for my $g (@good)
	{
		$n++;
		$c->compare("well-formed nested outer join $n", $g, ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
		my $p = plan_of($nodes[0], $g);
		like($p, qr/Pushed: (closed|join rows)/, "well-formed nested outer join $n: it is pushed") or diag($p);
	}
	my $i = 0;
	for my $q (@sql)
	{
		my ($kind, $s) = @$q;
		$i++;
		$c->compare("nested outer joins $kind$i", $s, ordered => 0, nodes => [ $i % 3 ], profiles => 0, normalize => 1, plans => \@NP);
	}
	# the aggregate over the family: a partial aggregation on the groups would count the pairs of its own groups only
	for my $j1 (@J)
	{
		my $a = "SELECT count(*), count(ke.id), count(kg.id), sum(ka.v) FROM public.ka CROSS JOIN public.kb $j1 public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id";
		$c->compare("nested outer joins, aggregate, $j1", $a, ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
	}
}

done_testing();
