# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/310_registry_rows.pl: the rows of kingres.extension_registry (review of phase 15, L5).  kingres.internal_ext_sync is executable by PUBLIC
# (the event triggers run it as the role of the statement) and runs with the rights of the owner; it rewrote the row of any name to what
# pg_extension says, so a login could erase the mark "partial" or "pending-removal" that the recovery of an operation that did not finish
# depends on.  And installed_by was the owner of the function, never the role that made the extension.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('rg', 2);
my ($n1, $n2) = @nodes;
for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE rg_plain LOGIN; CREATE ROLE rg_maker LOGIN; GRANT CREATE ON DATABASE postgres TO rg_maker}); }

# the login is the session user (SET ROLE does not change it): the rule is about who is connected
sub as_login
{
	my ($node, $role, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, $sql, extra_params => ['-U', $role, '-v', 'VERBOSITY=verbose']);
	return $err;
}

$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
is(reg_row($n1, 'kingres_fx_pure'), '1.0:managed', 'a managed extension has its row');

# --- a plain role cannot make a partial row say managed again
$n1->safe_psql('postgres', q{UPDATE kingres.extension_registry SET state = 'partial' WHERE name = 'kingres_fx_pure'});
my $err = as_login($n1, 'rg_plain', q{SELECT kingres.internal_ext_sync('kingres_fx_pure')});
is(reg_row($n1, 'kingres_fx_pure'), '1.0:partial', 'a plain role cannot overwrite the mark "partial"') or diag($err);
$n1->safe_psql('postgres', q{SELECT kingres.internal_ext_sync('kingres_fx_pure')});
is(reg_row($n1, 'kingres_fx_pure'), '1.0:managed', 'a superuser can (that is the recovery)');

# --- nor remove a row that is pending removal, although the extension is not there
$n1->safe_psql('postgres', q{INSERT INTO kingres.extension_registry (name, version, schema_name, state) VALUES ('kingres_fx_dep', '1.0', 'kingres_fx_dep', 'pending-removal')});
$err = as_login($n1, 'rg_plain', q{SELECT kingres.internal_ext_sync('kingres_fx_dep')});
is(reg_row($n1, 'kingres_fx_dep'), '1.0:pending-removal', 'a plain role cannot remove the mark "pending-removal"') or diag($err);
$n1->safe_psql('postgres', q{SELECT kingres.internal_ext_sync('kingres_fx_dep')});
is(reg_row($n1, 'kingres_fx_dep'), '', 'a superuser can');

# --- the rows that the statement of a role makes are still written, and say who made them
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
$err = as_login($n1, 'rg_maker', q{CREATE EXTENSION kingres_fx_pure});
is($err, '', 'a role makes a trusted extension') or diag($err);
is(reg_row($n1, 'kingres_fx_pure') . ' ' . reg_row($n2, 'kingres_fx_pure'), '1.0:managed 1.0:managed', '... and the rows of both nodes are written');
is($n1->safe_psql('postgres', q{SELECT installed_by FROM kingres.extension_registry WHERE name = 'kingres_fx_pure'}), 'rg_maker', 'installed_by is the role that made the extension, not the owner of the function');
is($n2->safe_psql('postgres', q{SELECT installed_by FROM kingres.extension_registry WHERE name = 'kingres_fx_pure'}), 'rg_maker', '... on the other node too');

done_testing();
