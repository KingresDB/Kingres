# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/365_repartition_choice.pl
#
# Which table a repartitioned join ships, with the settings that a user has (the switch is "on", not "force"):
#   a big table that an outer join preserves and a small dimension on the nullable side: the small table is sent whole to every group (as 0.9
#   did), the big one is not moved.  A preserved table is routed only when it is the only way (RIGHT or FULL JOIN to a big table, or nothing
#   can be sent whole).  The answers must be the single node's under every plan profile.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresShardCompare;

my $c = KingresShardCompare->new('rch', extra => "kingres_shard.enable_partial_aggregation = on\n");
my @nodes = $c->nodes;
my $RJ = 'Pushed: repartitioned join';

sub table { my ($create, $dist) = @_; $c->on_cluster($create . ($dist // '')); $c->on_single($create); }

sub plan_of
{
	my ($node, $sql, $pre) = @_;
	my ($rc, $out, $err) = run_sql($node, ($pre // '') . "EXPLAIN (VERBOSE, COSTS OFF) $sql");
	return $rc == 0 ? $out : "ERROR: $err";
}

table(q{CREATE TABLE public.o (id int PRIMARY KEY, cust int, amount int, note text)},
	q{; SELECT kingres.create_distributed_table('public.o', 'id', bucket_count => 12)});
table(q{CREATE TABLE public.cu (id int PRIMARY KEY, region int, name text)},
	q{; SELECT kingres.create_distributed_table('public.cu', 'id', colocate_with => 'public.o')});
$c->on_both(q{INSERT INTO public.cu SELECT g, g % 6, 'c' || g FROM generate_series(1, 30) g});
$c->on_both(q{INSERT INTO public.o SELECT g, CASE WHEN g % 7 = 0 THEN NULL WHEN g % 11 = 0 THEN 500 + g ELSE 1 + g % 30 END, g % 97, 'n' || (g % 20) FROM generate_series(1, 30000) g});
$c->on_every_node(q{ANALYZE});
$c->on_single(q{ANALYZE});

my @PLANS = ('pushed', { name => 'norepartition', settings => [ [ 'kingres_shard.enable_repartition_join', 'off' ] ] }, 'scan');

my @q = (
	[ 'a big preserved table, a small dimension, grouped by a column of the dimension', q{SELECT cu.name, count(*), sum(o.amount) FROM public.o LEFT JOIN public.cu ON cu.id = o.cust GROUP BY cu.name} ],
	[ 'the same, aggregated', q{SELECT cu.region, count(*), count(cu.id) FROM public.o LEFT JOIN public.cu ON cu.id = o.cust GROUP BY cu.region} ],
	[ 'the dimension written first, RIGHT JOIN', q{SELECT cu.region, count(*), count(cu.id) FROM public.cu RIGHT JOIN public.o ON cu.id = o.cust WHERE o.amount > 3 GROUP BY cu.region} ],
);
for my $f (@q)
{
	my ($name, $sql) = @$f;
	$c->compare("$name: the answers", $sql, ordered => 0, plans => \@PLANS, profiles => 0, normalize => 1);
	my $p = plan_of($nodes[0], $sql);
	like($p, qr/\Q$RJ\E|Pushed: closed|Pushed: join rows|partial aggregate/, "$name: it is pushed") or diag($p);
	like($p, qr/Repartition: cu broadcast/, "$name: the small nullable table is sent whole") or diag($p);
	unlike($p, qr/Repartition: o by/, "$name: the big preserved table is not moved");
}

done_testing();
