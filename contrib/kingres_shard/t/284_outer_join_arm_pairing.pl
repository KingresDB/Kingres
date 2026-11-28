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

done_testing();
