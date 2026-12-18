# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/383_add_node_confirms_when_it_can.pl: the confirmation after PREPARE TRANSACTION (internal_sync_confirm) is skipped for the node that
# add_node is adding only when that node does not have the function yet (t/382).  A new node that already has kingres_shard installed (the
# precheck allows the same version with empty tables) and a synchronous standby of its own is still asked: when the standby does not
# confirm, add_node fails instead of going on with a prepared record that a failover of the new node would lose.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_node run_sql);

my $n1 = make_node('cf1', extra => "kingres_shard.node_timeout = 3\n");
my $n2 = make_node('cf2', replication => 1);
my $n3 = make_node('cf3', replication => 1, extra => "track_functions = 'all'\n");
my $n4 = make_node('cf4');
$n1->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');
$n1->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n1->host, $n1->port));

# new nodes that have the extension already
$n2->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');
$n3->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');
$n4->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');

# n2 has a synchronous standby that nobody serves: its PREPARE waits, the wait is cancelled after node_timeout, and the answer of
# internal_sync_confirm is "no"
$n2->append_conf('postgresql.conf', "synchronous_standby_names = 'ghost'\n");
$n2->reload;
my ($rc, undef, $err) = run_sql($n1, sprintf("SELECT kingres.add_node('%s', %d)", $n2->host, $n2->port));
isnt($rc, 0, 'add_node of a new node that has the extension and a standby that does not confirm fails') or diag($err);
like($err, qr/did not confirm that its part of the transaction is durable/, '... with the message of the confirmation');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.node'), '1', 'the cluster did not get the node');
is($n2->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '0', '... and nothing stays prepared on it');

# n3 has the function and no standby to wait for: it is asked, and answers yes
is($n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n3->host, $n3->port)), '2', 'add_node of a new node that has the extension and needs no standby succeeds');
my $calls = '0';
for (1 .. 30)
{
	$calls = $n3->safe_psql('postgres', "SELECT coalesce(sum(calls), 0) FROM pg_stat_user_functions WHERE funcname = 'internal_sync_confirm'");
	last if $calls > 0;
	sleep 1;
}
is($n3->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '0', '... and nothing stays prepared on it');
cmp_ok($calls, '>', 0, '... and the new node was asked internal_sync_confirm');
unlike(PostgreSQL::Test::Utils::slurp_file($n3->logfile), qr/ERROR:/, '... with no error in the log of the new node');

# n4 has a function that raises undefined_function from inside: that is a failed confirmation, not "nothing to confirm"
$n4->safe_psql('postgres', q{ALTER EXTENSION kingres_shard DROP FUNCTION kingres.internal_sync_confirm(integer); DROP FUNCTION kingres.internal_sync_confirm(integer);
  CREATE FUNCTION kingres.internal_sync_confirm(integer) RETURNS boolean LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION USING ERRCODE = '42883', MESSAGE = 'function raised from inside'; END $$});
($rc, undef, $err) = run_sql($n1, sprintf("SELECT kingres.add_node('%s', %d)", $n4->host, $n4->port));
isnt($rc, 0, 'add_node refuses a new node whose confirmation raises undefined_function from inside') or diag($err);
like($err, qr/could not confirm the prepared transaction/, '... with the message of the confirmation');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.node'), '2', 'the cluster did not get that node');
is($n4->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '0', '... and nothing stays prepared on it');

done_testing();
