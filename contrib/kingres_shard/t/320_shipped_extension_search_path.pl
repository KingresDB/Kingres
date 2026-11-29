# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/320_shipped_extension_search_path.pl: the variant of t/252 for the objects of an extension that a shipped statement names (design/extension-management-phase15.md,
# "Security", item 4).  A function of the same name is planted in a schema that is first in the search_path of the database on every node (it raises when
# it is called); the statement that the sender ships names the function of the extension with its schema and the remote session runs with search_path =
# pg_catalog, so the planted function is never called and the answer is the one of the complete scan.
#
#   A. the plant works: a call that the search_path resolves to the planted function fails
#   B. a partial aggregation and a closed query that use the extension give the answer of the complete scan, and no planted function runs
#   C. the statement that the remote node got names the function with the schema of the extension

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql);

my @nodes = make_cluster('ss', 2, extra => "log_statement = 'all'\nkingres_shard.enable_partial_aggregation = on\n");
my ($n1, $n2) = @nodes;
$_->safe_psql('postgres', 'CREATE EXTENSION kingres_sketch') for @nodes;
$n1->safe_psql('postgres', q{
	CREATE TABLE public.s (id int, c int, g int, PRIMARY KEY (id, c));
	SELECT kingres.create_distributed_table('public.s', 'id', bucket_count => 8);
	INSERT INTO public.s SELECT i, c, i % 5 FROM generate_series(1, 120) i, generate_series(1, 3) c;
});
$_->safe_psql('postgres', 'ANALYZE') for @nodes;
$_->safe_psql('postgres', q{
	CREATE SCHEMA evil;
	CREATE FUNCTION evil.approx_count_distinct(int) RETURNS bigint LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'the planted function was called'; END $$;
	GRANT USAGE ON SCHEMA evil TO PUBLIC;
	ALTER DATABASE postgres SET search_path = evil, public;
}) for @nodes;

my $agg = q{SELECT g, kingres_sketch.approx_count_distinct(c) FROM public.s GROUP BY g ORDER BY g};
my $pre = "SET search_path = kingres_sketch, evil, public;\n";

# A
my ($rc, $out, $err) = run_sql($n1, "SET search_path = evil, kingres_sketch, public;\nSELECT approx_count_distinct(1)");
like($err, qr/the planted function was called/, 'A: the plant works: a name that the search_path resolves to the planted function runs it');

# B
my $want = $n1->safe_psql('postgres', $pre . "SET kingres_shard.shippable_extensions = 'none';\n$agg");
my $before = -s $n2->logfile;
my $got = $n1->safe_psql('postgres', $pre . $agg);
is($got, $want, 'B: a partial aggregation that uses the extension gives the answer of the complete scan');
my $log = slurp_file($n2->logfile, $before);
unlike($log, qr/the planted function was called/, 'B: and the planted function was not called on the other node');
like($log, qr/kingres_sketch\.approx_count_distinct/, 'C: the statement of the other node names the function with the schema of the extension');
unlike($log, qr/[^.]\bapprox_count_distinct\(/, 'C: ... and never by a bare name');

my $closed = q{SELECT id, kingres_sketch.approx_count_distinct(c) FROM public.s GROUP BY id ORDER BY id LIMIT 20};
$want = $n1->safe_psql('postgres', $pre . "SET kingres_shard.shippable_extensions = 'none';\n$closed");
$got = $n1->safe_psql('postgres', $pre . $closed);
is($got, $want, 'B: a closed query gives the same');

done_testing();
