# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/350_write_from.pl
#
# UPDATE ... FROM and DELETE ... USING of a distributed table that read other tables (write_from.c, kingres_shard 0.10).  Every
# statement is run on one node of the three-node cluster (the node rotates) and on a single ordinary node that holds the same rows;
# the tables written, and the RETURNING rows, must be the single node's afterwards.  Data with NULL keys, duplicate keys in the read
# side, an empty read side, skew (most rows on a few keys), and a distribution column that is not called id.
#
#   A. colocated: the read side stays on the groups (a table of the group joined on the keys, a chain of such tables, a reference table)
#   B. moved: the read side is read by the origin and routed by the key (another colocation group, a local table, a sub-select with
#      an aggregate, a VALUES list, a function, a join) or sent whole to every group (no key to route by)
#   C. RETURNING, parameters and prepared statements, a statement in a function
#   D. what is refused, with the reason, and the switch
#   E. the plan names the path; the limit on the rows of the read side

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresShardCompare;

my $c = KingresShardCompare->new('wf');
my @nodes = $c->nodes;
my $single = $c->single;
my $turn = 0;
my $COLOC = 'Pushed: colocated UPDATE ... FROM / DELETE ... USING';
my $ROUTED = 'Pushed: UPDATE ... FROM / DELETE ... USING with a read side routed by the distribution key';
my $WHOLE = 'Pushed: UPDATE ... FROM / DELETE ... USING with a read side sent whole to every group';

sub table { my ($create, $dist) = @_; $c->on_cluster($create . ($dist // '')); $c->on_single($create); }
sub local_table { my ($sql) = @_; $c->on_every_node($sql); $c->on_single($sql); }

sub plan_of
{
	my ($node, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, "EXPLAIN (COSTS OFF) $sql");
	return $rc == 0 ? $out : "ERROR: $err";
}

# the statement on the single node and on a node of the cluster; the tables afterwards are compared
sub wr
{
	my ($name, $sql, $path, @tables) = @_;
	my $k = $turn++ % 3;
	like(plan_of($nodes[$k], $sql), qr/\Q$path\E/, "$name: planned as: $path (node " . ($k + 1) . ")") if defined $path;
	my ($rs, $os, $es) = run_sql($single, $sql);
	my ($rd, $od, $ed) = run_sql($nodes[$k], $sql);
	is($rs, 0, "$name: the single node runs the statement") or diag($es);
	is($rd, 0, "$name: the cluster runs the statement") or diag($ed);
	is(KingresShardCompare::normalize($od, 0), KingresShardCompare::normalize($os, 0), "$name: the RETURNING rows are the single node's");
	$c->compare_tables($_, order_by => $_ eq 'public.tk' ? 'kk' : 'id', name => "$name: $_") for @tables;
	return $os;
}

# the number of rows affected, in a function (a nested statement) and by the single node
sub wr_count
{
	my ($name, $sql, @tables) = @_;
	my $k = $turn++ % 3;
	my $n = $c->compare_dml($name, $sql, node => $k);
	$c->compare_tables($_, order_by => $_ eq 'public.tk' ? 'kk' : 'id', name => "$name: $_") for @tables;
	return $n;
}

sub refused
{
	my ($name, $sql, $re, @tables) = @_;
	my $k = $turn++ % 3;
	my ($rd, $od, $ed) = run_sql($nodes[$k], $sql);
	isnt($rd, 0, "$name: the cluster refuses it");
	like($ed, $re, "$name: the error");
	$c->compare_tables($_, order_by => $_ eq 'public.tk' ? 'kk' : 'id', name => "$name: $_ unchanged") for @tables;
}

# ---------------------------------------------------------------------------
# the tables
# ---------------------------------------------------------------------------
table(q{CREATE TABLE public.t (id int PRIMARY KEY, v text, n int, g int)},
	q{; SELECT kingres.create_distributed_table('public.t', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.s (id int PRIMARY KEY, tid int, w text, h int)},
	q{; SELECT kingres.create_distributed_table('public.s', 'id', colocate_with => 'public.t')});
table(q{CREATE TABLE public.u (id int PRIMARY KEY, x int)},
	q{; SELECT kingres.create_distributed_table('public.u', 'id', colocate_with => 'public.t')});
table(q{CREATE TABLE public.a (id int PRIMARY KEY, x text, m int)},
	q{; SELECT kingres.create_distributed_table('public.a', 'id', bucket_count => 7)});
table(q{CREATE TABLE public.tk (kk int PRIMARY KEY, val text, n int)},
	q{; SELECT kingres.create_distributed_table('public.tk', 'kk', colocate_with => 'public.t')});
table(q{CREATE TABLE public.r (k int PRIMARY KEY, label text)},
	q{; SELECT kingres.create_reference_table('public.r')});
local_table(q{CREATE TABLE public.loc (x int, y text, z int)});
local_table(q{CREATE TABLE public.loc2 (x int, y text, z int)});
local_table(q{CREATE TABLE public.loc0 (x int, y text)});
$c->on_both(q{INSERT INTO public.r SELECT g, repeat('R', 1 + g % 4) FROM generate_series(0, 40) g});
# t: ids 1..120; g is NULL for every 13th row
$c->on_both(q{INSERT INTO public.t SELECT g, 't' || g, g % 7, CASE WHEN g % 13 = 0 THEN NULL ELSE g % 10 END FROM generate_series(1, 120) g});
# s: ids 60..200, tid points into t (NULL for every 11th row), many rows share a tid
$c->on_both(q{INSERT INTO public.s SELECT g, CASE WHEN g % 11 = 0 THEN NULL ELSE 1 + g % 50 END, 'w' || g, g % 50 FROM generate_series(60, 200) g});
$c->on_both(q{INSERT INTO public.u SELECT g, g * 3 FROM generate_series(40, 90) g});
$c->on_both(q{INSERT INTO public.a SELECT g, 'a' || g, g % 9 FROM generate_series(100, 160) g});
$c->on_both(q{INSERT INTO public.tk SELECT g, 'k' || g, g % 5 FROM generate_series(1, 80) g});
foreach my $sql (
	q{INSERT INTO public.loc SELECT g, 'l' || g, g % 5 FROM generate_series(90, 170) g},
	# duplicate keys with the same values, a NULL key, rows with no match
	q{INSERT INTO public.loc2 SELECT g % 40 + 1, 'd' || (g % 40), g % 3 FROM generate_series(1, 120) g},
	q{INSERT INTO public.loc2 VALUES (NULL, 'nullkey', 9), (1000, 'nomatch', 1)})
{
	$c->on_every_node($sql);
	$c->on_single($sql);
}
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});

# ---------------------------------------------------------------------------
# A. colocated
# ---------------------------------------------------------------------------
wr('a table of the group joined on the keys, UPDATE',
	q{UPDATE public.t SET v = s.w, n = s.h FROM public.s WHERE t.id = s.id AND s.h > 10}, $COLOC, 'public.t');
wr('the same, DELETE',
	q{DELETE FROM public.s USING public.t WHERE s.id = t.id AND t.n < 3}, $COLOC, 'public.s', 'public.t');
wr('a chain of three tables of the group',
	q{UPDATE public.t SET g = u.x FROM public.s, public.u WHERE t.id = s.id AND s.id = u.id}, $COLOC, 'public.t');
wr('a reference table and a table of the group',
	q{UPDATE public.t SET v = r.label || s.w FROM public.s, public.r WHERE t.id = s.id AND r.k = t.n}, $COLOC, 'public.t');
wr('a distribution column that is not called id',
	q{UPDATE public.tk SET val = t.v FROM public.t WHERE tk.kk = t.id AND t.g IS NOT NULL}, $COLOC, 'public.tk');
wr('the target joined to itself through another alias is not colocated by a key: refused as a read side moved (see B)',
	q{UPDATE public.t SET n = t2.n FROM public.t t2 WHERE t.id = t2.id + 1 AND t2.n IS NOT NULL}, $ROUTED, 'public.t');

# ---------------------------------------------------------------------------
# B. moved
# ---------------------------------------------------------------------------
wr('another colocation group, joined on the key of the target',
	q{UPDATE public.t SET v = a.x, n = a.m FROM public.a WHERE t.id = a.id}, $ROUTED, 'public.t');
wr('another colocation group, DELETE USING',
	q{DELETE FROM public.t USING public.a WHERE t.id = a.id AND a.m = 3}, $ROUTED, 'public.t');
wr('a table of the group joined on a column other than its key (routed by that column)',
	q{UPDATE public.t SET v = s.w FROM public.s WHERE t.id = s.tid AND s.h = 7}, $ROUTED, 'public.t');
wr('a local table',
	q{UPDATE public.t SET v = loc.y, n = loc.z FROM public.loc WHERE t.id = loc.x}, $ROUTED, 'public.t');
wr('a local table with a condition on the read side only, and one on both',
	q{UPDATE public.t SET n = loc.z + t.n FROM public.loc WHERE t.id = loc.x - 5 AND loc.z > 1 AND t.g IS NOT NULL}, $ROUTED, 'public.t');
wr('duplicate keys in the read side that carry the same values, a NULL key, a key with no row',
	q{UPDATE public.t SET v = loc2.y FROM public.loc2 WHERE t.id = loc2.x}, $ROUTED, 'public.t');
wr('an aggregate over a distributed table as the read side',
	q{UPDATE public.t SET n = q.c, v = q.mw FROM (SELECT h AS k, count(*) AS c, max(w) AS mw FROM public.s GROUP BY h) q WHERE t.id = q.k}, $ROUTED, 'public.t');
wr('a VALUES list',
	q{UPDATE public.t SET v = x.name FROM (VALUES (1, 'one'), (2, 'two'), (500, 'five hundred'), (NULL, 'nothing')) AS x(k, name) WHERE t.id = x.k}, $ROUTED, 'public.t');
wr('a function in FROM',
	q{UPDATE public.t SET n = gs FROM generate_series(1, 30) AS gs WHERE t.id = gs * 2}, $ROUTED, 'public.t');
wr('the key is an expression of the read side',
	q{UPDATE public.t SET v = 'e' || loc.y FROM public.loc WHERE t.id = loc.x - 50}, $ROUTED, 'public.t');
wr('a join of two tables that are not on the groups as the read side',
	q{UPDATE public.t SET v = a.x || loc.y FROM public.a, public.loc WHERE a.id = loc.x AND t.id = a.id}, $ROUTED, 'public.t');
wr('a LEFT JOIN as the read side (a join item is moved whole)',
	q{UPDATE public.t SET n = j.z FROM (public.a LEFT JOIN public.loc ON loc.x = a.id) AS j(i, x, m, lx, ly, z) WHERE t.id = j.i}, $ROUTED, 'public.t');
wr('some tables stay, one is moved',
	q{UPDATE public.t SET v = s.w || loc.y FROM public.s, public.loc WHERE t.id = s.id AND s.id = loc.x}, $ROUTED, 'public.t');
wr('no condition on the key: the read side is sent whole to every group',
	q{UPDATE public.t SET v = 'big' FROM public.loc WHERE loc.z = 4 AND t.n = loc.z - 3}, $WHOLE, 'public.t');
wr('the read side has no row',
	q{UPDATE public.t SET v = 'never' FROM public.loc0 WHERE t.id = loc0.x}, undef, 'public.t');
wr('the read side has no row, DELETE',
	q{DELETE FROM public.t USING public.loc0 WHERE t.id = loc0.x}, undef, 'public.t');
wr('a condition that no row meets',
	q{UPDATE public.t SET v = 'never' FROM public.loc WHERE t.id = loc.x AND loc.z > 100}, undef, 'public.t');
wr('skew: every row of the read side has the same key',
	q{UPDATE public.t SET v = 'hot' FROM (SELECT 7 AS k, g FROM generate_series(1, 300) g) q WHERE t.id = q.k}, $ROUTED, 'public.t');
wr('a distribution column that is not called id, a local table (rows)',
	q{UPDATE public.tk SET val = loc.y FROM public.loc WHERE tk.kk = loc.x - 80}, $ROUTED, 'public.tk');
wr('DELETE USING a local table, then the rows are gone',
	q{DELETE FROM public.u USING public.loc WHERE u.id = loc.x - 50}, $ROUTED, 'public.u');
wr('a reference table moved with a local one in the read side',
	q{UPDATE public.t SET v = r.label FROM public.r, public.loc WHERE r.k = loc.z AND t.id = loc.x - 85}, $ROUTED, 'public.t');

# ---------------------------------------------------------------------------
# C. RETURNING, parameters, functions
# ---------------------------------------------------------------------------
wr('RETURNING a column of the target and one of the moved read side',
	q{UPDATE public.t SET n = loc.z FROM public.loc WHERE t.id = loc.x - 20 RETURNING t.id, t.n, loc.y, loc.x}, $ROUTED, 'public.t');
wr('RETURNING a column of a table that stays',
	q{UPDATE public.t SET v = 'r' || s.w FROM public.s WHERE t.id = s.id AND s.h < 30 RETURNING t.id, s.w, t.v}, $COLOC, 'public.t');
wr('DELETE ... USING ... RETURNING',
	q{DELETE FROM public.t USING public.a WHERE t.id = a.id AND a.m = 4 RETURNING t.id, a.x, a.m}, $ROUTED, 'public.t');
wr('RETURNING * ',
	q{DELETE FROM public.u USING public.loc WHERE u.id = loc.x - 40 RETURNING *}, $ROUTED, 'public.u');
{
	my $k = $turn++ % 3;
	my $script = q{PREPARE wfp(int, text) AS UPDATE public.t SET v = $2 || loc.y FROM public.loc WHERE t.id = loc.x - 60 AND loc.z >= $1;
EXECUTE wfp(2, 'p');
EXECUTE wfp(3, 'q');
EXECUTE wfp(1, 'r');
EXECUTE wfp(0, 's');
EXECUTE wfp(4, 't');
EXECUTE wfp(2, 'u');
EXECUTE wfp(2, 'v');
};
	my ($rs, $os, $es) = run_sql($single, $script);
	my ($rd, $od, $ed) = run_sql($nodes[$k], $script);
	is($rs, 0, 'a prepared statement: the single node runs it') or diag($es);
	is($rd, 0, 'a prepared statement, run six times (the plan changes to a generic one): the cluster runs it') or diag($ed);
	$c->compare_tables('public.t', order_by => 'id', name => 'a prepared statement');
}
wr_count('the same statement in a function (a nested statement) counts the rows',
	q{UPDATE public.t SET v = 'nested' FROM public.loc WHERE t.id = loc.x - 70}, 'public.t');
wr_count('a colocated statement in a function',
	q{UPDATE public.t SET v = 'nc' FROM public.s WHERE t.id = s.id AND s.h = 3}, 'public.t');
wr_count('DELETE ... USING in a function',
	q{DELETE FROM public.tk USING public.loc WHERE tk.kk = loc.x - 85}, 'public.tk');
{
	# external parameters of a statement with a moved read side, sent as the extended protocol does
	my $k = $turn++ % 3;
	my $sql = q{DO $$ DECLARE lim int := 3; BEGIN UPDATE public.t SET n = loc.z + lim FROM public.loc WHERE t.id = loc.x - 30 AND loc.z < lim; END $$};
	my ($rs, $os, $es) = run_sql($single, $sql);
	my ($rd, $od, $ed) = run_sql($nodes[$k], $sql);
	is($rs, 0, 'a variable of a function in the statement: the single node') or diag($es);
	is($rd, 0, 'a variable of a function in the statement: the cluster') or diag($ed);
	$c->compare_tables('public.t', order_by => 'id', name => 'a variable of a function');
}


# a trigger on the target fires on the group that owns the row, once for each changed row, whatever path the statement took (CREATE TRIGGER on a distributed table is refused; a superuser makes it by hand on every node)
$c->on_every_node(q{CREATE FUNCTION public.wf_bump() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.n := coalesce(NEW.n, 0) + 1000; RETURN NEW; END $$});
$c->on_single(q{CREATE FUNCTION public.wf_bump() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.n := coalesce(NEW.n, 0) + 1000; RETURN NEW; END $$});
$c->on_every_node(q{SET kingres_shard.enable_routing = off; CREATE TRIGGER wf_bump BEFORE UPDATE ON public.t FOR EACH ROW EXECUTE FUNCTION public.wf_bump()});
$c->on_single(q{CREATE TRIGGER wf_bump BEFORE UPDATE ON public.t FOR EACH ROW EXECUTE FUNCTION public.wf_bump()});
wr('a BEFORE trigger of the target changes the new row, colocated',
	q{UPDATE public.t SET v = s.w FROM public.s WHERE t.id = s.id AND s.h = 5 RETURNING t.id, t.n}, $COLOC, 'public.t');
wr('... and with a read side that is sent',
	q{UPDATE public.t SET v = loc.y FROM public.loc WHERE t.id = loc.x - 60 AND loc.z = 2 RETURNING t.id, t.n}, $ROUTED, 'public.t');
$c->on_every_node(q{SET kingres_shard.enable_routing = off; DROP TRIGGER wf_bump ON public.t});
$c->on_single(q{DROP TRIGGER wf_bump ON public.t});
# ---------------------------------------------------------------------------
# D. refused, with the reason; the switch
# ---------------------------------------------------------------------------
refused('the distribution column is assigned',
	q{UPDATE public.t SET id = id + 1000 FROM public.loc WHERE t.id = loc.x}, qr/an UPDATE of the distribution column/, 'public.t');
$c->on_every_node(q{CREATE FUNCTION public.wf_plus(int) RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT $1 + 1'});
$c->on_single(q{CREATE FUNCTION public.wf_plus(int) RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT $1 + 1'});
refused('a user function in the SET list is not shipped',
	q{UPDATE public.t SET n = public.wf_plus(loc.z) FROM public.loc WHERE t.id = loc.x - 20}, qr/cannot be shipped|not shippable|not built in/, 'public.t');
refused('a user function in the condition is not shipped',
	q{UPDATE public.t SET n = 1 FROM public.loc WHERE t.id = loc.x - 20 AND public.wf_plus(t.n) > 2}, qr/cannot be shipped|not shippable|not built in/, 'public.t');
refused('a volatile function in the SET list',
	q{UPDATE public.t SET n = (random() * 0)::int FROM public.loc WHERE t.id = loc.x - 20}, qr/cannot be shipped|not shippable|not built in/, 'public.t');
refused('a sub-select in the condition',
	q{UPDATE public.t SET n = 1 FROM public.loc WHERE t.id = loc.x - 20 AND t.n IN (SELECT z FROM public.loc)}, qr/cannot be shipped|sub-select/, 'public.t');
refused('a whole row of the read side',
	q{UPDATE public.t SET v = loc::text FROM public.loc WHERE t.id = loc.x - 20}, qr/cannot be shipped|whole row/, 'public.t');
refused('a LATERAL item',
	q{UPDATE public.t SET n = q.k FROM public.loc, LATERAL (SELECT loc.x AS k) q WHERE t.id = q.k}, qr/LATERAL/, 'public.t');
refused('an update of the distribution column through a join',
	q{UPDATE public.t SET id = s.id + 5000 FROM public.s WHERE t.id = s.id}, qr/an UPDATE of the distribution column/, 'public.t');
{
	my $k = $turn++ % 3;
	my $sql = q{UPDATE public.t SET v = 'off' FROM public.loc WHERE t.id = loc.x - 20};
	my ($rd, $od, $ed) = run_sql($nodes[$k], "SET kingres_shard.enable_write_from = off;\n$sql");
	isnt($rd, 0, 'the switch is off: the statement is refused as in 0.9');
	like($ed, qr/spans shard groups and cannot be shipped/, 'the switch is off: the message of 0.9');
	$c->compare_tables('public.t', order_by => 'id', name => 'the switch is off: nothing changed');
}

# ---------------------------------------------------------------------------
# E. the plan, the bound
# ---------------------------------------------------------------------------
{
	my $p = plan_of($nodes[1], q{UPDATE public.t SET v = loc.y FROM public.loc WHERE t.id = loc.x});
	like($p, qr/Source SQL: SELECT .* FROM public\.loc/, 'EXPLAIN shows the SELECT that the origin runs');
	like($p, qr/Remote SQL: \/\* kingres:write-join-fragment place=-?\d+ rp=1 rt=1 \*\/ UPDATE public\.t SET v = ks_src\.c\d FROM/, 'EXPLAIN shows the text of the groups with its marker');
	like(plan_of($nodes[2], q{UPDATE public.t SET v = s.w FROM public.s WHERE t.id = s.id}),
		qr/Remote SQL: \/\* kingres:write-join-fragment place=-?\d+ rp=0 rt=0 \*\/ UPDATE public\.t SET v = s\.w FROM public\.s WHERE/, 'EXPLAIN shows the colocated text');
	my ($rd, $od, $ed) = run_sql($nodes[0], "SET kingres_shard.write_from_max_source_bytes = '1MB';\nUPDATE public.t SET v = q.s FROM (SELECT g AS k, repeat('x', 100) AS s FROM generate_series(1, 20000) g) q WHERE t.id = q.k");
	isnt($rd, 0, 'a read side above write_from_max_source_bytes is refused');
	like($ed, qr/write_from_max_source_bytes/, 'the error names the setting');
	$c->compare_tables('public.t', order_by => 'id', name => 'a refused statement changed nothing');

	# the setting is capped at 256MB, and a read side that is sent whole counts once for each group that receives it
	($rd, $od, $ed) = run_sql($nodes[0], q{SET kingres_shard.write_from_max_source_bytes = '300MB'});
	isnt($rd, 0, 'write_from_max_source_bytes above 256MB is refused');
	like($ed, qr/outside the valid range/, '... as out of range');
	my $q = q{(SELECT g AS k, repeat('x', 100) AS s FROM generate_series(1, 6000) g) q};
	($rd, $od, $ed) = run_sql($nodes[0], "SET kingres_shard.write_from_max_source_bytes = '1MB';\nUPDATE public.t SET v = q.s FROM $q WHERE t.id = q.k");
	is($rd, 0, 'a read side of about 650kB routed by the key fits in 1MB') or diag($ed);
	($rd, $od, $ed) = run_sql($nodes[0], "SET kingres_shard.write_from_max_source_bytes = '1MB';\nUPDATE public.t SET v = q.s FROM $q WHERE t.n = q.k % 7");
	isnt($rd, 0, 'the same read side sent whole to every group does not (it counts once for each group)');
	like($ed, qr/write_from_max_source_bytes/, '... and the error names the setting');
}

done_testing();

