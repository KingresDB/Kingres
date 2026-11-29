# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/318_extension_preload_checks.pl: the preload library of an extension (design/extension-management-phase15.md, class C and "What check_cluster reports").
#
#   A. an extension that needs a preloaded library is made when this server has it, and check_cluster has nothing to say
#   B. a node that has not loaded it: extension_library_not_loaded and preload_differs
#   C. the same libraries in another order: hook_order_differs, not preload_differs
#   D. KE004: the extension is refused on a server that has not loaded the library (nothing is made)
#   E. an extension of placement mapGroup is not reported as missing on the other nodes

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresExtTest qw(ext_cluster err_of);

my $three = "kingres_shard,kingres_columnar,kingres_ledger";
my @nodes = ext_cluster('pc', 2, extra => "shared_preload_libraries = '$three'\n");
my ($n1, $n2) = @nodes;

sub q1 { my ($n, $sql) = @_; return $n->safe_psql('postgres', $sql); }
sub problems
{
	return q1($n1, q{SELECT coalesce(string_agg(check_name || ':' || node_id, ' ' ORDER BY check_name, node_id), '') FROM kingres.check_cluster()});
}
sub preload_of { my ($n, $list) = @_; $n->append_conf('postgresql.conf', "shared_preload_libraries = '$list'\n"); $n->restart; }

# A
q1($n1, q{SELECT kingres.switch_extension_on('kingres_fx_hook')});
is(problems(), '', 'A: the extension is made where the library is loaded, and check_cluster has nothing to say');

# B
preload_of($n2, 'kingres_shard');
is(problems(), 'extension_library_not_loaded:2 preload_differs:2', 'B: a node that has not loaded the library is reported twice: the library, and the list');
like(q1($n1, q{SELECT detail FROM kingres.check_cluster() WHERE check_name = 'extension_library_not_loaded'}), qr/kingres_fx_hook needs the library kingres_columnar.*node 2/, 'B: ... and the detail names the extension, the library and the node');

# C
preload_of($n2, 'kingres_shard,kingres_ledger,kingres_columnar');
is(problems(), 'hook_order_differs:2', 'C: the same libraries in another order are reported as hook_order_differs only');
preload_of($n2, $three);
is(problems(), '', 'C: the same list again, nothing to report');

# D
q1($n1, q{SELECT kingres.switch_extension_off('kingres_fx_hook')});
preload_of($n1, 'kingres_shard');
my $err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_hook')});
like($err, qr/KE004.*extension "kingres_fx_hook" needs the library "kingres_columnar" in shared_preload_libraries/s, 'D: KE004 on a server that has not loaded the library');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_hook});
like($err, qr/KE004/, 'D: ... from the statement too');
is(q1($n2, q{SELECT count(*) FROM pg_extension WHERE extname = 'kingres_fx_hook'}), '0', 'D: nothing was made on the other node');

# E
preload_of($n1, $three);
q1($n1, q{SELECT kingres.switch_extension_on('kingres_fx_mapgroup')});
is(problems(), '', 'E: an extension of placement mapGroup is not reported as missing on the other nodes');

done_testing();
