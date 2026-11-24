# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/308_refused_removal.pl: an extension that the registry refuses but that is installed (it was made before the registry existed) can be
# dropped, and switched off, on every node (review of phase 15, L3).  The registry never lets such an extension be made or changed, but the
# operator who wants to get rid of one had no cluster operation: switch_extension_off answered KE002 and DROP EXTENSION changed one node.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

# a cluster whose registry does not know the refused fixture yet: the extension is made as an unlisted one, as it would have been before the registry
my @nodes = ext_cluster('rr', 3, extra => "kingres_shard.fixture_extensions = 'kingres_fx_pure'\n");
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);

sub everywhere
{
	my ($name) = @_;
	return join(' ', map { ext_at($_, $name) || '-' } @nodes);
}

# the registry of every node with or without the refused fixture (a setting of the postmaster: the nodes are restarted)
sub registry_with_refused
{
	my ($with) = @_;
	for my $n (@nodes)
	{
		$n->append_conf('postgresql.conf', "kingres_shard.fixture_extensions = 'kingres_fx_pure" . ($with ? ",kingres_fx_refused" : "") . "'\n");
		$n->restart;
	}
}

# the extension as it was before the registry refused it; afterwards the registry refuses it
sub install_by_hand
{
	registry_with_refused(0);
	for my $n (@nodes) { $n->safe_psql('postgres', "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION kingres_fx_refused"); }
	registry_with_refused(1);
}

install_by_hand();
is(everywhere('kingres_fx_refused'), join(' ', ("1.0${AT}kingres_fx_refused") x 3), 'the extension is on every node (made before the registry knew it)');
is(reg_row($n1, 'kingres_fx_refused'), '1.0:unmanaged', '... recorded as unmanaged');

# now the registry refuses it (install_by_hand has done that)
like(err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_refused')}), qr/KE002/, 'switch_extension_on of it is still KE002');
like(err_of($n1, q{ALTER EXTENSION kingres_fx_refused UPDATE TO '1.1'}), qr/KE002/, 'and so is an update');

# --- switch_extension_off drops it on every node
my $res = $n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_refused')});
like($res, qr/"removed": true/, 'switch_extension_off removes a refused extension that is installed');
is(everywhere('kingres_fx_refused'), '- - -', '... on every node');
is(join('', map { reg_row($_, 'kingres_fx_refused') } @nodes), '', '... and the rows are gone');

# --- DROP EXTENSION reaches the other nodes too
install_by_hand();
$n1->safe_psql('postgres', q{DROP EXTENSION kingres_fx_refused});
is(everywhere('kingres_fx_refused'), '- - -', 'DROP EXTENSION of a refused extension that is installed is made on every node');

# --- the nodes that still have it follow a node that has dropped it
install_by_hand();
$n1->safe_psql('postgres', q{ALTER EVENT TRIGGER kingres_extension_drop DISABLE; DROP EXTENSION kingres_fx_refused; ALTER EVENT TRIGGER kingres_extension_drop ENABLE});
is(everywhere('kingres_fx_refused'), '- ' . join(' ', ("1.0${AT}kingres_fx_refused") x 2), 'a node that dropped it alone');
$res = $n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_refused')});
like($res, qr/"removed": false/, 'switch_extension_off answers for a node that is already without it');
is(everywhere('kingres_fx_refused'), '- - -', '... and the others follow');

# --- what is not installed and refused stays refused
like(err_of($n1, q{CREATE EXTENSION kingres_fx_refused}), qr/KE002/, 'it cannot be made again');
like(err_of($n1, q{SELECT kingres.switch_extension_on('citus')}), qr/KE002/, 'switch_extension_on of another refused one is KE002');

done_testing();
