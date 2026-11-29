# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/362_repartition_outer.pl
#
# The repartitioned join of kingres_shard 0.10 (repartition.c, fragment_scan.c, pushdown.c): a table that an outer join preserves can be the
# one that is shipped (LEFT, RIGHT and FULL JOIN), and several tables can be shipped in one statement.  The data has NULL keys on both sides,
# duplicate keys, keys that match nothing on either side, empty sides and skew.  The answer under each plan profile (repartitioned with the
# switch on "force", without the partial aggregation, without repartitioning, the row-moving scan) must be the single node's.
#
#   A. a preserved table is shipped: LEFT, RIGHT and FULL JOIN, conditions in ON and in WHERE, aggregates, three tables, NULL keys
#   B. several tables are shipped: two sent whole, one routed and one sent whole, three tables
#   C. what stays on the complete scan, with the reason in EXPLAIN (VERBOSE)
#   D. (t/363 has the checks that a group makes of the text of such a join)
#   D2. nested outer joins whose ON clauses repeat each other's equalities (the arm check), row by row against the single node
#   E. a generated list of statements over the new shapes
# KS_SEED sets the seed (it is printed); KS_COUNT the number of generated statements (default 120).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresShardCompare;

my $c = KingresShardCompare->new('rou', extra => "kingres_shard.enable_repartition_join = force
kingres_shard.enable_partial_aggregation = on
");
my @nodes = $c->nodes;
my $FS = 'Kingres Fragment Scan';
my $RJ = 'Pushed: repartitioned join';

sub table { my ($create, $dist) = @_; $c->on_cluster($create . ($dist // '')); $c->on_single($create); }

sub plan_of
{
	my ($node, $sql, $verbose) = @_;
	my ($rc, $out, $err) = run_sql($node, "EXPLAIN (" . ($verbose ? "VERBOSE, " : "") . "COSTS OFF) $sql");
	return $rc == 0 ? $out : "ERROR: $err";
}

table(q{CREATE TABLE public.o (id int PRIMARY KEY, cust int, far int, amount int, note text, f float8)},
	q{; SELECT kingres.create_distributed_table('public.o', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.cu (id int PRIMARY KEY, region int, name text)},
	q{; SELECT kingres.create_distributed_table('public.cu', 'id', colocate_with => 'public.o')});
table(q{CREATE TABLE public.it (id int PRIMARY KEY, ord int, sku int)},
	q{; SELECT kingres.create_distributed_table('public.it', 'id', colocate_with => 'public.o')});
table(q{CREATE TABLE public.fr (id int PRIMARY KEY, w int, label text)},
	q{; SELECT kingres.create_distributed_table('public.fr', 'id', bucket_count => 7)});
table(q{CREATE TABLE public.rg (k int PRIMARY KEY, label text)},
	q{; SELECT kingres.create_reference_table('public.rg')});
table(q{CREATE TABLE public.em (id int PRIMARY KEY, cust int)},
	q{; SELECT kingres.create_distributed_table('public.em', 'id', colocate_with => 'public.o')});
$c->on_both(q{INSERT INTO public.rg VALUES (0, 'R0'), (1, 'R1'), (2, 'R2'), (3, 'R3'), (4, 'R4'), (5, 'R5')});
# customers 1..240 (some with no region, some with no name); orders point at them: a quarter have no customer (NULL), some name one that
# does not exist, many share a key (skew: every 7th order is for customer 3)
$c->on_both(q{INSERT INTO public.cu SELECT g, CASE WHEN g % 31 = 0 THEN NULL ELSE g % 6 END, CASE WHEN g % 29 = 0 THEN NULL ELSE 'c' || g END FROM generate_series(1, 240) g});
$c->on_both(q{INSERT INTO public.o SELECT g, CASE WHEN g % 4 = 0 THEN NULL WHEN g % 7 = 0 THEN 3 WHEN g % 11 = 0 THEN 1000 + g ELSE 1 + (g * 7) % 240 END,
	CASE WHEN g % 13 = 0 THEN NULL ELSE 1 + g % 90 END, CASE WHEN g % 17 = 0 THEN NULL ELSE g % 97 END, 'n' || (g % 20), (g % 50) / 4.0 FROM generate_series(1, 600) g});
$c->on_both(q{INSERT INTO public.it SELECT g, CASE WHEN g % 19 = 0 THEN NULL ELSE 1 + (g * 7) % 600 END, g % 13 FROM generate_series(1, 400) g});
$c->on_both(q{INSERT INTO public.fr SELECT g, g % 9, 'f' || g FROM generate_series(1, 80) g});
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});

my @PLANS = ('pushed',
	{ name => 'nopartial', settings => [ [ 'kingres_shard.enable_partial_aggregation', 'off' ] ] },
	{ name => 'norepartition', settings => [ [ 'kingres_shard.enable_repartition_join', 'off' ] ] },
	'scan');

sub eq_path
{
	my ($name, $sql, %opt) = @_;
	$c->compare($name, $sql, ordered => $opt{ordered} // 0, plans => \@PLANS, profiles => 0, normalize => 1, path => [ $FS, $RJ ]);
	if ($opt{plan})
	{
		like(plan_of($nodes[1], $sql), $opt{plan}, "$name: EXPLAIN says what is shipped");
	}
}

# ---------------------------------------------------------------------------
# A. a preserved table is shipped
# ---------------------------------------------------------------------------
my $NULLKEEP = qr/Repartition: o by cust -> placement of colocation \d+ \(\d+ buckets\), NULL keys kept/;
eq_path('LEFT JOIN, the preserved table is routed',
	q{SELECT o.id, o.amount, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust}, plan => $NULLKEEP);
eq_path('RIGHT JOIN, the preserved table (written second) is routed',
	q{SELECT cu.id, cu.name, o.id FROM public.cu RIGHT JOIN public.o ON cu.id = o.cust}, plan => $NULLKEEP);
eq_path('FULL JOIN: unmatched rows of both sides are emitted once',
	q{SELECT o.id, cu.id, cu.name FROM public.o FULL JOIN public.cu ON cu.id = o.cust}, plan => $NULLKEEP);
eq_path('FULL JOIN with a condition on the shipped table in ON',
	q{SELECT o.id, o.amount, cu.id FROM public.o FULL JOIN public.cu ON cu.id = o.cust AND o.amount > 40});
eq_path('LEFT JOIN with a condition on the preserved table in ON: it decides the NULLs, not the presence of the row',
	q{SELECT o.id, o.amount, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust AND o.amount > 40});
eq_path('LEFT JOIN with a condition on the nullable table in ON and one on the preserved table in WHERE',
	q{SELECT o.id, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust AND cu.region = 2 WHERE o.far > 30});
eq_path('LEFT JOIN, a WHERE that is NULL where the join did not match',
	q{SELECT o.id, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust WHERE cu.id IS NULL});
eq_path('LEFT JOIN, a restriction of the table that stays does not drop the unmatched rows',
	q{SELECT o.id, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust AND cu.id = 3});
eq_path('LEFT JOIN with a restriction on the key of the table that stays',
	q{SELECT o.id, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust WHERE cu.id < 20 OR cu.id IS NULL});
eq_path('an aggregate over the preserved side',
	q{SELECT cu.region, count(*), count(o.id), sum(o.amount) FROM public.o RIGHT JOIN public.cu ON cu.id = o.cust GROUP BY cu.region});
eq_path('an aggregate that counts the unmatched rows',
	q{SELECT count(*), count(cu.id), count(o.id) FROM public.o FULL JOIN public.cu ON cu.id = o.cust});
eq_path('GROUP BY the key of the shipped table',
	q{SELECT o.cust, count(*), count(cu.id) FROM public.o LEFT JOIN public.cu ON cu.id = o.cust GROUP BY o.cust});
eq_path('three tables, the preserved one shipped, a table of the group joined to the one that stays',
	q{SELECT o.id, cu.name, it.sku FROM public.o LEFT JOIN public.cu ON cu.id = o.cust LEFT JOIN public.it ON it.id = cu.id});
eq_path('a reference table above the join',
	q{SELECT o.id, cu.name, rg.label FROM public.o LEFT JOIN public.cu ON cu.id = o.cust LEFT JOIN public.rg ON rg.k = cu.region});
eq_path('ORDER BY and LIMIT above the join',
	q{SELECT o.id, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust ORDER BY o.id LIMIT 25}, ordered => 1);
eq_path('an empty table that stays: every row of the shipped table is unmatched',
	q{SELECT o.id, em.id FROM public.o LEFT JOIN public.em ON em.id = o.cust});
eq_path('an empty table that is shipped: every row of the one that stays is unmatched',
	q{SELECT em.id, cu.id FROM public.em FULL JOIN public.cu ON cu.id = em.cust});

# ---------------------------------------------------------------------------
# B. several tables are shipped
# ---------------------------------------------------------------------------
eq_path('two tables sent whole: neither has a column to be routed by',
	q{SELECT o.id, it.id, cu.id FROM public.o JOIN public.it ON it.sku = o.amount % 13 JOIN public.cu ON cu.region = o.far % 6 WHERE o.id < 60 AND it.id < 60}, plan => qr/broadcast.*broadcast/s);
eq_path('one routed and one sent whole',
	q{SELECT o.id, fr.w, cu.name FROM public.o JOIN public.fr ON fr.id = o.far JOIN public.cu ON cu.id = o.cust}, plan => qr/Repartition: /);
eq_path('a table that stays with two shipped by their join columns',
	q{SELECT o.id, it.sku, cu.name FROM public.o JOIN public.it ON it.ord = o.id JOIN public.cu ON cu.id = o.cust WHERE o.id < 300});
eq_path('two shipped and a LEFT JOIN: one preserved and routed, one nullable and sent whole',
	q{SELECT o.id, cu.name, fr.label FROM public.o LEFT JOIN public.cu ON cu.id = o.cust LEFT JOIN public.fr ON fr.w = o.amount % 9 WHERE o.id < 200});
eq_path('an aggregate over two shipped tables',
	q{SELECT fr.w, count(*), sum(o.amount), count(cu.id) FROM public.o JOIN public.fr ON fr.id = o.far LEFT JOIN public.cu ON cu.id = o.cust GROUP BY fr.w});
eq_path('a cross join with the table that stays',
	q{SELECT o.id, it.id FROM public.o CROSS JOIN public.it WHERE o.id < 12 AND it.id < 7});

# ---------------------------------------------------------------------------
# B2. the whole statement runs on the groups when it is closed (every group of the result depends on the rows of one shard group):
#     aggregates that cannot be split (count(DISTINCT)), DISTINCT, GROUP BY the key of a table that stays or the key a table was routed by
# ---------------------------------------------------------------------------
my $CLOSED = qr/Pushed: repartitioned join, closed/;
eq_path('closed: count(DISTINCT) grouped by the key of the table that stays',
	q{SELECT cu.id, count(DISTINCT o.note), sum(o.amount) FROM public.o JOIN public.cu ON cu.id = o.cust GROUP BY cu.id}, plan => $CLOSED);
eq_path('closed: grouped by the key a table was routed by, with an aggregate that has no combine function',
	q{SELECT o.cust, count(DISTINCT o.note), max(cu.name) FROM public.o JOIN public.cu ON cu.id = o.cust GROUP BY o.cust}, plan => $CLOSED);
eq_path('closed: DISTINCT covering the key',
	q{SELECT DISTINCT cu.id, cu.region FROM public.o JOIN public.cu ON cu.id = o.cust WHERE o.amount > 10}, plan => $CLOSED);
eq_path('closed: ORDER BY and LIMIT are applied by this node to the rows of the groups',
	q{SELECT cu.id, count(DISTINCT o.note) AS n FROM public.o JOIN public.cu ON cu.id = o.cust GROUP BY cu.id ORDER BY n DESC, cu.id LIMIT 12}, ordered => 1, plan => $CLOSED);
eq_path('closed: with HAVING',
	q{SELECT cu.id, count(DISTINCT o.note) FROM public.o JOIN public.cu ON cu.id = o.cust GROUP BY cu.id HAVING count(*) > 2}, plan => $CLOSED);
eq_path('closed: a preserved routed table, NULL keys form their own group',
	q{SELECT o.cust, count(DISTINCT o.note), count(cu.id) FROM public.o LEFT JOIN public.cu ON cu.id = o.cust GROUP BY o.cust}, plan => $CLOSED);
eq_path('closed: two shipped tables',
	q{SELECT cu.id, count(DISTINCT fr.w), count(*) FROM public.o JOIN public.fr ON fr.id = o.far JOIN public.cu ON cu.id = o.cust GROUP BY cu.id});
{
	my $sql = q{SELECT cu.region, count(DISTINCT o.note) FROM public.o JOIN public.cu ON cu.id = o.cust GROUP BY cu.region};
	$c->compare('not closed: the groups of the result span shard groups, so the scan answers', $sql, ordered => 0, plans => \@PLANS, profiles => 0, normalize => 1);
	unlike(plan_of($nodes[0], $sql), $CLOSED, '... and no closed path is planned');
}
# DISTINCT ON is not part of the closed path: the row it keeps of each group depends on the order of the rows, and a group reads its rows in
# its own order.  The scan answers (the first row of each key by the ORDER BY, which is total here).
{
	my $sql = q{SELECT DISTINCT ON (cu.id) cu.id, o.id AS oid, o.amount FROM public.o JOIN public.cu ON cu.id = o.cust ORDER BY cu.id, o.amount, o.id};
	$c->compare('DISTINCT ON over a repartitioned join: the answers', $sql, ordered => 1, plans => \@PLANS, profiles => 0, normalize => 1);
	unlike(plan_of($nodes[0], $sql), $CLOSED, 'DISTINCT ON over a repartitioned join: no closed path is planned');
}
# ---------------------------------------------------------------------------
# C. what stays on the complete scan, with the reason
# ---------------------------------------------------------------------------
sub scan_only
{
	my ($name, $sql, $why) = @_;
	my $p = plan_of($nodes[2], $sql, 1);
	unlike($p, qr/\Q$RJ\E/, "$name: not repartitioned");
	like($p, $why, "$name: EXPLAIN (VERBOSE) has the reason") if $why;
	$c->compare("$name: the scan answers", $sql, ordered => 0, plans => ['scan', 'pushed'], profiles => 0, normalize => 1);
}
scan_only('a FULL JOIN of tables joined on an expression',
	q{SELECT o.id, cu.id FROM public.o FULL JOIN public.cu ON cu.id = o.cust + 1}, qr/Repartition: not used.*preserved side/s);
scan_only('a condition of WHERE that names only a table that would be shipped on the nullable side',
	q{SELECT cu.id, o.id FROM public.cu LEFT JOIN public.o ON o.cust = cu.id WHERE o.amount IS NULL}, qr/Repartition: not used/);


# A found fault of 0.9 that the shipped tables could have hit too: the ON clause of an outer join does not pair the tables inside one arm
# with each other.  (o CROSS JOIN it) LEFT JOIN cu ON cu.id = o.id AND cu.id = it.id has every pair of an o and an it (36 pairs here), and a
# group only has the pairs of its own rows: no path may take the two equalities for a join of o and it on their keys.
{
	my $sql = q{SELECT count(*), count(cu.id) FROM public.o CROSS JOIN public.it LEFT JOIN public.cu ON cu.id = o.id AND cu.id = it.id WHERE o.id < 7 AND it.id < 7};
	$c->compare('an outer join does not pair the tables of its preserved arm', $sql, ordered => 0, profiles => 0, normalize => 1,
		plans => [ 'pushed', 'scan', { name => 'pushjoin', settings => [ [ 'kingres_shard.enable_pushdown_join', 'on' ], [ 'kingres_shard.enable_partial_aggregation', 'on' ] ] },
				   { name => 'norepartition', settings => [ [ 'kingres_shard.enable_repartition_join', 'off' ], [ 'kingres_shard.enable_pushdown_join', 'on' ], [ 'kingres_shard.enable_partial_aggregation', 'on' ] ] } ]);
	my $sql2 = q{SELECT o.id, it.id, cu.id FROM public.o CROSS JOIN public.it LEFT JOIN public.cu ON cu.id = o.id AND cu.id = it.id WHERE o.id < 7 AND it.id < 7};
	$c->compare('... and the rows', $sql2, ordered => 0, profiles => 0, normalize => 1,
		plans => [ 'pushed', 'scan', { name => 'pushjoin', settings => [ [ 'kingres_shard.enable_pushdown_join', 'on' ] ] } ]);
	unlike(plan_of($nodes[0], $sql), qr/\Q$RJ\E|Pushed: join rows|Pushed: closed/, '... and none of the paths is chosen');
}

# The same arm, but a WHERE clause pairs its two tables on their keys: then a group has the right pairs and the join is pushed as in 0.9
# (the check of the arms runs when every equality of the statement is known, not at the outer join).
{
	my $sql = q{SELECT o.id, it.id, cu.id FROM public.o CROSS JOIN public.it LEFT JOIN public.cu ON cu.id = o.id WHERE o.id = it.id AND o.id < 40};
	my $sqla = q{SELECT count(*), count(cu.id) FROM public.o CROSS JOIN public.it LEFT JOIN public.cu ON cu.id = o.id WHERE o.id = it.id};
	$c->compare('a WHERE clause pairs the tables of the arm: the rows', $sql, ordered => 0, profiles => 0, normalize => 1,
		plans => [ 'pushed', 'scan', { name => 'pushjoin', settings => [ [ 'kingres_shard.enable_pushdown_join', 'on' ] ] } ]);
	$c->compare('a WHERE clause pairs the tables of the arm: the count', $sqla, ordered => 0, profiles => 0, normalize => 1,
		plans => [ 'pushed', 'scan', { name => 'pushjoin', settings => [ [ 'kingres_shard.enable_pushdown_join', 'on' ], [ 'kingres_shard.enable_partial_aggregation', 'on' ] ] } ]);
	like(plan_of($nodes[0], $sql), qr/Pushed: (closed|join rows)/, '... and it is pushed');
}
# ---------------------------------------------------------------------------
# D2. nested outer joins whose ON clauses repeat each other's equalities (the arm check of pushdown.c)
#     A found fault of 0.1.0 that its first fix did not close: (a CROSS JOIN b) LEFT JOIN e ON e.k = a.k AND e.k = b.k LEFT JOIN g ON g.k = a.k AND
#     g.k = b.k.  The ON clause of an outer join says which rows match; it pairs nothing inside an arm, and two joins above an arm that repeat
#     each other's equalities must not cover for each other.  Every shape is compared row by row with the single node (keys fall on
#     different groups: 14 consecutive ids in 12 buckets), under the plan profiles that push the join down and under the scan.
# ---------------------------------------------------------------------------
for my $t (qw(ka kb ke kg ki))
{
	table(qq{CREATE TABLE public.$t (id int PRIMARY KEY, v int)}, q{; SELECT kingres.create_distributed_table('public.} . $t . q{', 'id', colocate_with => 'public.o')});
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
		{ name => 'pushjoin', settings => [ [ 'kingres_shard.enable_pushdown_join', 'on' ], [ 'kingres_shard.enable_partial_aggregation', 'on' ] ] },
		{ name => 'norepartition', settings => [ [ 'kingres_shard.enable_repartition_join', 'off' ], [ 'kingres_shard.enable_pushdown_join', 'on' ], [ 'kingres_shard.enable_partial_aggregation', 'on' ] ] });
	my $review = q{SELECT ka.id, kb.id, ke.id, kg.id FROM public.ka CROSS JOIN public.kb LEFT JOIN public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id};
	$c->compare('two enclosing joins that repeat each other: the rows', $review, ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
	$c->compare('... and the count', q{SELECT count(*), count(ke.id), count(kg.id) FROM public.ka CROSS JOIN public.kb LEFT JOIN public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id},
		ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
	unlike(plan_of($nodes[0], $review), qr/\Q$RJ\E|Pushed: join rows|Pushed: closed/, '... and no path is chosen for it');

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
	my ($pushed, $n) = (0, 0);
	for my $g (@good)
	{
		$n++;
		$c->compare("well-formed nested outer join $n", $g, ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
		my $p = plan_of($nodes[0], $g);
		like($p, qr/Pushed: (closed|join rows)/, "well-formed nested outer join $n: it is pushed") or diag($p);
	}
	my $i = 0;
	my %cnt;
	for my $q (@sql)
	{
		my ($kind, $s) = @$q;
		$i++;
		$cnt{$kind}++;
		$c->compare("nested outer joins $kind$i", $s, ordered => 0, nodes => [ $i % 3 ], profiles => 0, normalize => 1, plans => \@NP);
	}
	note(join(', ', map { "$_ $cnt{$_}" } sort keys %cnt));
	# aggregates over the pushable family: a partial aggregation on the groups would count the pairs of its own groups only
	for my $j1 (@J)
	{
		my $a = "SELECT count(*), count(ke.id), count(kg.id), sum(ka.v) FROM public.ka CROSS JOIN public.kb $j1 public.ke ON ke.id = ka.id AND ke.id = kb.id LEFT JOIN public.kg ON kg.id = ka.id AND kg.id = kb.id";
		$c->compare("nested outer joins, aggregate, $j1", $a, ordered => 0, profiles => 0, normalize => 1, plans => \@NP);
	}
}
# ---------------------------------------------------------------------------
# E. generated
# ---------------------------------------------------------------------------
my @po = ('true', 'o.id <= 300', 'o.amount > 40', 'o.cust IS NULL OR o.amount < 10', 'o.id % 3 = 0', 'o.far BETWEEN 10 AND 60', 'o.amount IS NULL');
my @pc = ('true', 'cu.id <= 120', 'cu.region = 2', 'cu.name IS NOT NULL', 'cu.region IS NULL', 'cu.id = 17');
my @jt = ('LEFT JOIN', 'RIGHT JOIN', 'FULL JOIN', 'LEFT JOIN');
my @agg = ('count(*)', 'count(o.amount), sum(o.amount)', 'min(o.note), max(cu.name)', 'count(cu.id), count(o.id)', 'count(*) FILTER (WHERE o.amount > 30), min(cu.id)');
my %SLOTS = (po => \@po, pc => \@pc, jt => \@jt, agg => \@agg,
	tail => [ '', ' ORDER BY 1, 2, 3 LIMIT 40', ' ORDER BY 1, 2, 3' ],
	tail2 => [ '', ' ORDER BY 1, 2 LIMIT 40', ' ORDER BY 1, 2' ],
	tailg => [ '', ' ORDER BY 1', ' ORDER BY 1 DESC LIMIT 3' ]);
my @shapes = (
	[ 'gen:outer',      "SELECT o.id, cu.id, cu.name FROM public.o {jt} public.cu ON cu.id = o.cust AND ({po}) WHERE ({pc}) OR cu.id IS NULL{tail}" ],
	[ 'gen:outer_on_c', "SELECT o.id, cu.id FROM public.o {jt} public.cu ON cu.id = o.cust AND ({pc}){tail2}" ],
	[ 'gen:agg',        "SELECT cu.region, {agg} FROM public.o {jt} public.cu ON cu.id = o.cust AND ({po}) GROUP BY cu.region{tailg}" ],
	[ 'gen:agg_key',    "SELECT o.cust, count(*), count(cu.id) FROM public.o {jt} public.cu ON cu.id = o.cust AND ({pc}) GROUP BY o.cust{tailg}" ],
	[ 'gen:three',      "SELECT o.id, cu.id, it.sku FROM public.o {jt} public.cu ON cu.id = o.cust AND ({po}) LEFT JOIN public.it ON it.id = cu.id{tail}" ],
	[ 'gen:fr',         "SELECT o.id, fr.w, cu.id FROM public.o JOIN public.fr ON fr.id = o.far {jt} public.cu ON cu.id = o.cust AND ({pc}) WHERE ({po}){tail}" ],
);
my @templates = map { { name => $_->[0], sql => $_->[1], ordered => 0, slots => \%SLOTS } } @shapes;
my $g = $c->generator(templates => \@templates);
my $COUNT = $ENV{KS_COUNT} // 120;
my (%n, %repartitioned);
my $i = 0;
for my $q ($g->queries($COUNT))
{
	$i++;
	my $node = $g->next_int(3);
	my $sql = $q->{sql};
	my $text = length($sql) > 110 ? substr($sql, 0, 110) . '...' : $sql;
	$n{ $q->{name} }++;
	$repartitioned{ $q->{name} }++ if index(plan_of($nodes[$node], $sql), $RJ) >= 0;
	$c->compare("generated $i ($q->{name}) from node " . ($node + 1) . ": $text", $sql, ordered => 0, nodes => [$node], profiles => 0,
		plans => \@PLANS, normalize => 1);
}
my ($total, $rep) = (0, 0);
for my $name (keys %n) { $total += $n{$name}; $rep += $repartitioned{$name} // 0; }
note(join(', ', map { "$_ " . ($repartitioned{$_} // 0) . "/$n{$_}" } sort keys %n));
cmp_ok($rep, '>=', int(0.6 * $total), "most of the generated statements were repartitioned ($rep of $total)");

done_testing();
