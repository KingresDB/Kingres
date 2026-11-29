# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# Helpers of the tests of the extension management of phase 15 (t/300, t/301, t/302): a cluster whose nodes know the fixture
# extensions of t/fixtures, and short readers of what a node has.

package KingresExtTest;

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use KingresShardTest qw(make_cluster run_sql);
use Exporter 'import';

our @EXPORT_OK = qw(fixtures_conf ext_cluster err_of ext_at reg_row fixture_dir);

sub fixture_dir { return "$FindBin::RealBin/fixtures"; }

# The settings that make the fixture entries part of the registry of a node and let the node find their files (PostgreSQL 18 and 19:
# extension_control_path).  The fixtures are pure SQL; they are in no registry that is shipped.
sub fixtures_conf
{
	my $dir = fixture_dir();
	return "kingres_shard.fixture_extensions = 'kingres_fx_pure,kingres_fx_dep,kingres_fx_lock,kingres_fx_mapgroup,kingres_fx_refused,kingres_fx_cascade,kingres_fx_cascade2,kingres_fx_catch,kingres_fx_lockreq,kingres_fx_nosu,kingres_fx_am,kingres_fx_node,kingres_fx_hook,kingres_fx_lockcol'\n"
	  . "extension_control_path = '$dir:\$system'\n";
}

sub ext_cluster
{
	my ($prefix, $count, %opt) = @_;
	my $extra = fixtures_conf() . (delete $opt{extra} // '');
	return make_cluster($prefix, $count, extra => $extra, %opt);
}

# The error text of a statement with its SQLSTATE ("ERROR:  KE001: ...").
sub err_of
{
	my ($node, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, $sql, extra_params => ['-v', 'VERBOSITY=verbose']);
	return $err;
}

# "version@schema" of an extension on a node, or ''.
sub ext_at
{
	my ($node, $name) = @_;
	return $node->safe_psql('postgres', qq{
		SELECT coalesce(string_agg(e.extversion || chr(64) || n.nspname, ','), '')
		  FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = '$name'});
}

# "version:state" of the row of kingres.extension_registry on a node, or ''.
sub reg_row
{
	my ($node, $name) = @_;
	return $node->safe_psql('postgres', qq{
		SELECT coalesce(string_agg(version || ':' || state, ','), '') FROM kingres.extension_registry WHERE name = '$name'});
}

1;
