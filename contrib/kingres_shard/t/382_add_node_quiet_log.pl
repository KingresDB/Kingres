# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/382_add_node_quiet_log.pl: add_node makes the extension on the new node in the transaction that it prepares; the confirmation after
# PREPARE TRANSACTION (internal_sync_confirm) is not asked of that node (its answer is "nothing to confirm"), so the log of the new node
# has no error about a missing schema or function.  A participant of the cluster is still asked (t/275).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster);

my ($n1, $n2) = make_cluster('aq', 2);
is($n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.node'), '2', 'the cluster has both nodes');
is($n2->safe_psql('postgres', 'SELECT count(*) FROM kingres.node'), '2', '... and the new node has its catalog');

for my $n ($n1, $n2)
{
	my $log = PostgreSQL::Test::Utils::slurp_file($n->logfile);
	unlike($log, qr/ERROR:.*internal_sync_confirm/, $n->name . ': the log has no error about the confirmation of a prepared transaction');
	unlike($log, qr/ERROR:  schema "kingres" does not exist/, $n->name . ': ... nor a missing schema');
}

done_testing();
