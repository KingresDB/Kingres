# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/353_repartition_keys.pl
#
# What a group accepts of the text of a repartitioned join in which a table that an outer join preserves is shipped (kingres_shard 0.10).
# The marker names, for each shipped sub-select, the column that its rows were routed by (rk=<attno>[,<attno>...], 0 for a table that every
# group has whole).  The group treats such a sub-select as a distributed table whose distribution column is that column, and runs the text
# only if its analysis finds one key class: the text must equate that column with the key of the tables that stay, and an outer join must
# have the equality in its ON clause.  Without rk the sub-select is a copy that every group has, as before (t/261): a copy on the preserved
# side of an outer join is refused, because every group would emit its unmatched rows.
#
#   A. the text of the origin runs with its marker; the same text with no rk, rk=0 or an rk of another column is refused
#   B. a malformed rk (a wrong count, a number out of range) is refused as a marker that is not valid
#   C. the same rules for the first step of a partial aggregation

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql);

my ($n1, $n2) = make_cluster('rk', 2, extra => "kingres_shard.enable_repartition_join = force\nkingres_shard.enable_partial_aggregation = on\n");
$n1->safe_psql('postgres', q{
	CREATE TABLE public.o (id int PRIMARY KEY, cust int, amount int);
	SELECT kingres.create_distributed_table('public.o', 'id', bucket_count => 12);
	CREATE TABLE public.cu (id int PRIMARY KEY, name text);
	SELECT kingres.create_distributed_table('public.cu', 'id', colocate_with => 'public.o');
	INSERT INTO public.cu SELECT g, 'c' || g FROM generate_series(1, 100) g;
	INSERT INTO public.o SELECT g, 1 + g % 100, g % 7 FROM generate_series(1, 500) g;
});
$_->safe_psql('postgres', 'ANALYZE') for ($n1, $n2);

sub as_node
{
	my ($node, $id, $sql) = @_;
	my $tok = $node->safe_psql('postgres', "SELECT kingres.internal_forward_token(current_user, $id)");
	local $ENV{PGOPTIONS} = "-c kingres_shard.forwarded=on -c kingres_shard.forward_token=$tok";
	$sql .= ';' unless $sql =~ m{\\g\z};
	return run_sql($node, "\\set VERBOSITY verbose\nBEGIN;\n$sql\nROLLBACK;");
}

my $PLACE = $n1->safe_psql('postgres', q{SELECT kingres.internal_placement_hash(1)});
my ($rc, $plan, $err) = run_sql($n1, q{EXPLAIN (VERBOSE, COSTS OFF) SELECT o.id, o.amount, cu.name FROM public.o LEFT JOIN public.cu ON cu.id = o.cust});
my ($text) = $plan =~ /Remote SQL: (.*)$/m;
ok(defined $text && $plan =~ /NULL keys kept/, 'the statement is repartitioned with the preserved table o shipped') or diag($plan . $err);
like($text, qr/unnest\(\$1, \$2, \$3\) u\(c1, c2, c3\)/i, 'the text has the shipped table as a sub-select over unnest of three array parameters') or diag($text);
# psql binds its parameters without a type: the test says the type in the text (the deparser writes unnest in lower case on PostgreSQL 19)
sub typed
{
	my ($t) = @_;
	my $n = 0;
	$t =~ s{unnest\(((?:\$\d+(?:, )?)+)\)}{ my $l = $1; $n = () = $l =~ /\$\d+/g; $l =~ s/(\$\d+)/$1::text[]/g; "UNNEST($l)" }ie or die "the shape of the text changed: $t";
	return ($t, $n);
}
($text) = typed($text);

sub fragment
{
	my ($marker_tail, $body, @args) = @_;
	return "/* kingres:query-fragment place=$PLACE$marker_tail */ DECLARE ks_f NO SCROLL CURSOR FOR $body\n\\bind " . join(' ', map { "'$_'" } @args) . " \\g";
}
my @arrays = ('{1,2,3,4,5,6}', '{3,4,5,NULL,7,1000}', '{1,2,3,4,5,6}');

# A
($rc, my $out, $err) = as_node($n2, 2, fragment(' rp=1 rk=2', $text, @arrays));
is($rc, 0, 'A: the text with its marker (rp=1 rk=2: o routed by cust) and its arrays runs on a group') or diag($err);
($rc, $out, $err) = as_node($n2, 2, fragment(' rp=1', $text, @arrays));
isnt($rc, 0, 'A: the same text with no rk: the shipped table is a copy on the preserved side of a LEFT JOIN, refused');
like($err, qr/replicated|preserved/, '... for that reason') or diag($err);
unlike($err, qr/KS001/, '... not as a stale map');
($rc, $out, $err) = as_node($n2, 2, fragment(' rp=1 rk=0', $text, @arrays));
isnt($rc, 0, 'A: rk=0 (sent whole) is the same: refused');
unlike($err, qr/KS001/, '... not as a stale map');
($rc, $out, $err) = as_node($n2, 2, fragment(' rp=1 rk=3', $text, @arrays));
isnt($rc, 0, 'A: rk=3 (routed by amount, which the text does not equate with the key of cu): refused');
unlike($err, qr/KS001/, '... not as a stale map');
($rc, $out, $err) = as_node($n2, 2, fragment(' rp=1 rk=1', $text, @arrays));
isnt($rc, 0, 'A: rk=1 (routed by id, which the text does not equate with the key of cu): refused');
($rc, $out, $err) = as_node($n2, 2, fragment(' rp=1 rk=2', "SELECT o.id, cu.name FROM public.cu LEFT JOIN (SELECT NULL::text AS id, u.c1::int4 AS cust, NULL::text AS amount FROM UNNEST(\$1::text[]) u(c1)) o ON cu.id = o.cust + 1", '{1,2,3}'));
isnt($rc, 0, 'A: a text that equates the routed column only through an expression: refused');
unlike($err, qr/KS001/, '... not as a stale map');

# B
for my $bad (' rp=1 rk=2,3', ' rp=1 rk=', ' rp=1 rk=-1', ' rp=1 rk=99999', ' rp=1 rk=a', ' rp=2 rk=2', ' rk=2')
{
	($rc, $out, $err) = as_node($n2, 2, fragment($bad, $text, @arrays));
	isnt($rc, 0, "B: the marker '$bad' is refused");
	unlike($err, qr/KS001/, '... not as a stale map');
}

# C
($rc, my $pplan, $err) = run_sql($n1, q{EXPLAIN (VERBOSE, COSTS OFF) SELECT cu.name, count(o.id), count(*) FROM public.o LEFT JOIN public.cu ON cu.id = o.cust GROUP BY cu.name});
my ($ptext) = $pplan =~ /Remote SQL: (.*)$/m;
ok(defined $ptext && $pplan =~ /partial aggregate/ && $pplan =~ /NULL keys kept/, 'C: the grouped aggregate is a partial aggregation with the preserved table shipped') or diag($pplan . $err);
my $pn;
($ptext, $pn) = typed($ptext);
sub pfragment
{
	my ($marker_tail, $body, @args) = @_;
	return "/* kingres:partial-fragment place=$PLACE$marker_tail */ DECLARE ks_f NO SCROLL CURSOR FOR $body\n\\bind " . join(' ', map { "'$_'" } @args) . " \\g";
}
my @parrays = @arrays[0 .. $pn - 1];
($rc, $out, $err) = as_node($n2, 2, pfragment(' rp=1 rk=2', $ptext, @parrays));
is($rc, 0, 'C: the first step of the aggregation with its marker runs') or diag($err);
($rc, $out, $err) = as_node($n2, 2, pfragment(' rp=1', $ptext, @parrays));
isnt($rc, 0, 'C: with no rk it is refused (a copy on the preserved side)');
unlike($err, qr/KS001/, '... not as a stale map');
($rc, $out, $err) = as_node($n2, 2, pfragment(' rp=1 rk=2,2', $ptext, @parrays));
isnt($rc, 0, 'C: a wrong number of keys is refused');

done_testing();
