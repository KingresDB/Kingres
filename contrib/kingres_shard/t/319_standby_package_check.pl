# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/319_standby_package_check.pl: the package check of a standby at its registration (design/extension-management-phase15.md, "add_node and standbys").
#
#   A. a standby that does not have the files of a managed extension (its version is not available there): KE003, nothing registered
#   B. a standby that does not preload a library that the primary of its group preloads: KE004, nothing registered
#   C. a standby that has both is registered, and the libraries of an extension are the same files (internal_ext_package)

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_standby register_standby run_sql);
use KingresExtTest qw(ext_cluster err_of fixture_dir);

my @nodes = ext_cluster('sp', 2, replication => 1, extra => "shared_preload_libraries = 'kingres_shard,kingres_columnar'\n");
my ($n1, $n2) = @nodes;
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});

my $sb = make_standby($n2, 'sp_s2');
my $dir = fixture_dir();

# A
$sb->append_conf('postgresql.conf', "extension_control_path = '\$system'\n");
$sb->restart;
my $err = err_of($n1, sprintf("SELECT kingres.add_node('%s', %d, 1, 'standby')", $sb->host, $sb->port));
like($err, qr/KE004.*standby .* does not have version 1\.0 of extension "kingres_fx_pure"/s, 'A: a standby without the files of a managed extension is refused with KE004');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.node WHERE role = 'standby'}), '0', 'A: nothing was registered');

# B
$sb->append_conf('postgresql.conf', "extension_control_path = '$dir:\$system'\nshared_preload_libraries = 'kingres_shard'\n");
$sb->restart;
$err = err_of($n1, sprintf("SELECT kingres.add_node('%s', %d, 1, 'standby')", $sb->host, $sb->port));
like($err, qr/KE004.*does not preload the library "kingres_columnar"/s, 'B: a standby that does not preload a library of its primary is refused with KE004');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.node WHERE role = 'standby'}), '0', 'B: nothing was registered');

# C
$sb->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_shard,kingres_columnar'\n");
$sb->restart;
my $id = register_standby($n1, $sb, 1);
like($id, qr/^\d+$/, 'C: a standby that has the files and the libraries is registered');
my $mine = $n2->safe_psql('postgres', q{SELECT kingres.internal_ext_package('kingres_shard')});
like($mine, qr/^\$libdir\/kingres_shard=[0-9a-f]{64}$/, 'C: the libraries of an extension are named with the digest of the file');
$sb->poll_query_until('postgres', q{SELECT kingres.internal_ext_package('kingres_shard') IS NOT NULL});
is($sb->safe_psql('postgres', q{SELECT kingres.internal_ext_package('kingres_shard')}), $mine, 'C: ... and the standby has the same file');
is($n1->safe_psql('postgres', q{SELECT kingres.internal_file_digest('../etc/passwd') IS NULL}), 't', 'C: a name that is not a plain library name has no digest');

done_testing();
