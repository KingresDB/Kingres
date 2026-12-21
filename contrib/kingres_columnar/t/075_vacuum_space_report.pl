# contrib/kingres_columnar/t/075_vacuum_space_report.pl
#
# Issue 107: plain VACUUM compacts many small stripes by writing the copies at the end of the
# file, and the replaced stripes become free space that the NEXT VACUUM lists for reuse (C8); the
# file does not shrink, and columnar_info(...).unreferenced_bytes counts the listed blocks too.
# That is the design, and this test holds it down and checks what VACUUM VERBOSE reports about it:
#  1. 150 transactions of 2000 rows make 150 stripes; the first VACUUM merges them and the file
#     grows by the copies; unreferenced_bytes is what the merge replaced.
#  2. The second VACUUM VERBOSE says that those blocks are listed free for reuse, in the same
#     number as unreferenced_bytes, and none is left unlisted; the file does not change.
#  3. An insert smaller than the free space is written over the listed blocks: the file does not
#     grow and unreferenced_bytes falls by what the stripes took.
#  4. A third VACUUM keeps the table readable and columnar_check finds nothing.
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use FindBin;
use lib $FindBin::RealBin;
use KcReserve qw(new_node q1);
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

my $node = new_node('vsr');
my $BS = 8192;

sub size { return q1($node, "SELECT pg_relation_size('t')"); }
sub unref { return q1($node, "SELECT unreferenced_bytes FROM kingres.columnar_info('t')"); }
sub stripes { return q1($node, "SELECT stripes FROM kingres.columnar_info('t')"); }

q1($node, "CREATE TABLE t (id bigint, v bigint) USING columnar");
for my $i (1 .. 150)
{
	my $lo = ($i - 1) * 2000;
	q1($node, "INSERT INTO t SELECT $lo + g, ($lo + g) * 7 FROM generate_series(1, 2000) g");
}
is(stripes(), 150, '1: 150 small stripes');
my $s0 = size();
is(unref(), 0, '1: nothing unreferenced yet');

q1($node, "VACUUM t");
cmp_ok(stripes(), '<', 10, '1: the first VACUUM merged them: ' . stripes() . ' stripes');
my $s1 = size();
my $u1 = unref();
cmp_ok($s1, '>', $s0, "1: the copies were written at the end of the file: $s0 -> $s1 bytes");
cmp_ok($u1, '>', 0, "1: the replaced stripes are unreferenced: $u1 bytes");

# 2
my ($ret, $out, $err) = $node->psql('postgres', "VACUUM (VERBOSE) t");
is($ret, 0, '2: the second VACUUM VERBOSE runs');
like($err, qr/columnar: file of \d+ blocks, \d+ used by stripes, (\d+) listed free for the next stripes to reuse, 0 unreferenced and not listed/,
	'2: it reports the blocks listed free, none left unlisted');
my ($listed) = $err =~ /(\d+) listed free/;
is($listed * $BS, $u1, "2: the listed blocks are what unreferenced_bytes counts: $u1 bytes");
is(size(), $s1, '2: the file did not change');
is(unref(), $u1, '2: unreferenced_bytes did not change (listed blocks are still counted)');

# 3
q1($node, "INSERT INTO t SELECT 1000000 + g, g FROM generate_series(1, 100000) g");
is(size(), $s1, '3: the insert was written over the listed blocks, the file did not grow');
cmp_ok(unref(), '<', $u1, '3: unreferenced_bytes fell: ' . unref() . ' bytes');

# 4
q1($node, "VACUUM t");
is(q1($node, "SELECT count(*) FROM t"), 400000, '4: all rows are there');
is(q1($node, "SELECT count(*) FROM kingres.columnar_check()"), 0, '4: columnar_check finds nothing');

done_testing();
