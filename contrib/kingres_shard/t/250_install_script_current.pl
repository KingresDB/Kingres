# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/250_install_script_current.pl: the committed kingres_shard--0.8.sql is the output of mk-install-script.sh (review P12R-02).
#
# The install script of 0.8 is generated from the 0.7 install script and the 0.7--0.8 upgrade script.  A change of the 0.7 scripts (a merge
# of a fix for 0.7) leaves a stale 0.8.sql that git does not flag: a fresh install then differs from an upgrade.  The test generates the
# file again into a temporary place and compares.

use strict;
use warnings FATAL => 'all';
use FindBin;
use File::Compare;
use PostgreSQL::Test::Utils;
use Test::More;

my $dir = "$FindBin::RealBin/..";
my $tmp = PostgreSQL::Test::Utils::tempdir();
my $out = "$tmp/kingres_shard--0.8.sql";
plan skip_all => 'mk-install-script.sh is not in this copy' unless -f "$dir/mk-install-script.sh";

local $ENV{KS_INSTALL_SCRIPT_OUT} = $out;
my $rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs');
ok(-s $out, '... and writes the install script');
is(compare($out, "$dir/kingres_shard--0.8.sql"), 0,
	'kingres_shard--0.8.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.8.sql $out");

# the install script of 0.9 is the 0.8 install script with the 0.8--0.9 upgrade script appended
my $out9 = "$tmp/kingres_shard--0.9.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_09} = $out9;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.9');
is(compare($out9, "$dir/kingres_shard--0.9.sql"), 0,
	'kingres_shard--0.9.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.9.sql $out9");

# the install script of 0.10 is the 0.9 install script with the 0.9--0.10 upgrade script appended
my $out10 = "$tmp/kingres_shard--0.10.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_010} = $out10;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.10');
is(compare($out10, "$dir/kingres_shard--0.10.sql"), 0,
	'kingres_shard--0.10.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.10.sql $out10");

# the install script of 0.11 is the 0.10 install script with the 0.10--0.11 upgrade script appended
my $out11 = "$tmp/kingres_shard--0.11.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_011} = $out11;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.11');
is(compare($out11, "$dir/kingres_shard--0.11.sql"), 0,
	'kingres_shard--0.11.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.11.sql $out11");

# the install script of 0.12 is the 0.11 install script with the 0.11--0.12 upgrade script appended
my $out12 = "$tmp/kingres_shard--0.12.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_012} = $out12;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.12');
is(compare($out12, "$dir/kingres_shard--0.12.sql"), 0,
	'kingres_shard--0.12.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.12.sql $out12");

# the install script of 0.13 is the 0.12 install script with the 0.12--0.13 upgrade script appended
my $out13 = "$tmp/kingres_shard--0.13.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_013} = $out13;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.13');
is(compare($out13, "$dir/kingres_shard--0.13.sql"), 0,
	'kingres_shard--0.13.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.13.sql $out13");

# the install script of 0.14 is the 0.13 install script with the 0.13--0.14 upgrade script appended
my $out14 = "$tmp/kingres_shard--0.14.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_014} = $out14;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.14');
is(compare($out14, "$dir/kingres_shard--0.14.sql"), 0,
	'kingres_shard--0.14.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.14.sql $out14");

# the install script of 0.15 is the 0.14 install script with the 0.14--0.15 upgrade script appended
my $out15 = "$tmp/kingres_shard--0.15.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_015} = $out15;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.15');
is(compare($out15, "$dir/kingres_shard--0.15.sql"), 0,
	'kingres_shard--0.15.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.15.sql $out15");

# the install script of 0.16 is the 0.15 install script with the 0.15--0.16 upgrade script appended
my $out16 = "$tmp/kingres_shard--0.16.sql";
local $ENV{KS_INSTALL_SCRIPT_OUT_016} = $out16;
$rc = system('sh', "$dir/mk-install-script.sh");
is($rc, 0, 'mk-install-script.sh runs again for 0.16');
is(compare($out16, "$dir/kingres_shard--0.16.sql"), 0,
	'kingres_shard--0.16.sql is what mk-install-script.sh generates (run it in contrib/kingres_shard and commit the result)')
  or diag("diff -u $dir/kingres_shard--0.16.sql $out16");

# The comment on the catalog column partition_method said "Nothing sets it in this version" from 0.7 on, and a table that the user partitioned sets it.
# The released scripts cannot change; the generator corrects the text for 0.10 only.
sub slurp { my ($p) = @_; open(my $fh, '<', $p) or die "$p: $!"; local $/; my $t = <$fh>; close($fh); return $t; }
my $stale = 'Nothing sets it in this version';
my $s09 = slurp("$dir/kingres_shard--0.9.sql");
my $s10 = slurp("$dir/kingres_shard--0.10.sql");
ok(index($s09, $stale) >= 0, 'the released 0.9 script keeps its text (it never changes)');
is(index($s10, $stale), -1, 'the 0.10 script does not say that nothing sets partition_method');
ok(index($s10, 'It is set when a table that the user') >= 0, '... it says when the column is set');


done_testing();
