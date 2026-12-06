# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# contrib/kingres_timepart/t/014_gap_corpus.pl
#
# The rule of the holes in the partitions ahead (issue 55) exists twice: in SQL (kingres.timepart__first_gap, kingres.timepart__covered_until) and in the
# control plane (ops/partition_gap.go, the answer for a database whose extension is older).  t/gap_corpus.json is the one corpus of both: cases of
# partitions, of ranges that a run would create, and of the three times the rule is asked with, with the answers of the Go rule.  The Go test
# TestGapCorpus (kingres/control-plane/internal/ops) checks the file against the Go rule; this test checks it against the SQL functions.  Times are
# whole hours from 2026-01-01 00:00 UTC.

use strict;
use warnings FATAL => 'all';
use FindBin;
use JSON::PP;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

my $file = "$FindBin::RealBin/gap_corpus.json";
open(my $fh, '<', $file) or BAIL_OUT("cannot read $file: $!");
my $cases = decode_json(do { local $/; <$fh> });
close $fh;

my $node = PostgreSQL::Test::Cluster->new('gapc');
$node->init;
$node->start;
$node->safe_psql('postgres', q{CREATE EXTENSION kingres_timepart; ALTER DATABASE postgres SET search_path = public;});

sub ts { my ($h) = @_; return "(timestamptz '2026-01-01 00:00:00+00' + interval '$h hours')"; }
sub tsa { my ($l) = @_; return 'ARRAY[' . join(',', map { ts($_) } @$l) . ']::timestamptz[]'; }

my ($bad, $n) = (0, 0);
for my $c (@$cases)
{
	my $sql = "SET timezone = 'UTC'; CREATE TABLE gc (ts timestamptz NOT NULL) PARTITION BY RANGE (ts);\n";
	my $i = 0;
	for my $p (@{ $c->{partitions} })
	{
		$sql .= sprintf("CREATE TABLE gc_%d PARTITION OF gc FOR VALUES FROM (%s) TO (%s);\n", $i++, ts($p->[0]), ts($p->[1]));
	}
	my $los = tsa([ map { $_->[0] } @{ $c->{extras} } ]);
	my $his = tsa([ map { $_->[1] } @{ $c->{extras} } ]);
	$sql .= "SELECT coalesce((SELECT extract(epoch FROM g.gap_from - " . ts(0) . ")::bigint / 3600 || ',' || extract(epoch FROM g.gap_to - " . ts(0)
	  . ")::bigint / 3600 FROM kingres.timepart__first_gap('gc'::regclass::oid, " . ts($c->{after}) . ", " . ts($c->{before}) . ", $los, $his) g), 'none');\n";
	$sql .= "SELECT coalesce((SELECT (extract(epoch FROM kingres.timepart__covered_until('gc'::regclass::oid, " . ts($c->{at}) . ") - " . ts(0)
	  . ")::bigint / 3600)::text), 'none');\n";
	$sql .= "DROP TABLE gc;\n";
	my $out = $node->safe_psql('postgres', $sql);
	my @lines = split /\n/, $out;
	my $want_gap = $c->{gap} ? join(',', @{ $c->{gap} }) : 'none';
	my $want_cov = defined $c->{covered} ? "$c->{covered}" : 'none';
	$n++;
	if ($lines[0] ne $want_gap || $lines[1] ne $want_cov)
	{
		$bad++;
		diag("case $c->{id}: SQL says gap=$lines[0] covered=$lines[1]; the corpus says gap=$want_gap covered=$want_cov");
	}
}
is($bad, 0, "the SQL functions answer as the corpus does in all $n cases");
cmp_ok($n, '>=', 100, 'the corpus is not trivial');

$node->stop;
done_testing();
