# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# A session that ends closes its node connections with a Terminate message.
#
# The control plane calls kingres.check_cluster() and kingres.internal_node_exec() about every 15
# seconds, each in a new session of its own.  The control sessions that those calls cache (and the
# sessions of kingres_shard_get_conn) were left open when the backend exited, so the other node logged
# "SSL error: unexpected eof while reading" and "could not receive data from client: Connection reset
# by peer" for every session that ended.  This test runs the calls over SSL in a new session each time
# and requires the log of the other node to stay free of those lines.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster);

my $dir = PostgreSQL::Test::Utils::tempdir;
my $rc = system('openssl', 'req', '-new', '-x509', '-days', '2', '-nodes', '-subj', '/CN=localhost',
	'-out', "$dir/server.crt", '-keyout', "$dir/server.key");
plan skip_all => 'openssl is not available to make a certificate' if $rc != 0;
chmod 0600, "$dir/server.key";

my $ssl = "ssl = on\nssl_cert_file = '$dir/server.crt'\nssl_key_file = '$dir/server.key'\n"
  . "kingres_shard.node_conninfo = 'sslmode=require'\n";
my ($n1, $n2) = make_cluster('ne', 2, tcp => 1, extra => $ssl);

my $log = $n2->logfile;
my $before = -s $log;

for my $i (1 .. 4)
{
	# a session of its own each time: the cached sessions are closed when it ends
	$n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.check_cluster()');
	$n1->safe_psql('postgres', 'SELECT kingres.internal_node_exec(2, $$SELECT 1$$)');
}

# Let node 2 log the end of the last session.
$n2->poll_query_until('postgres',
	q{SELECT count(*) = 0 FROM pg_stat_activity WHERE application_name LIKE 'kingres_shard%'});
my $text = PostgreSQL::Test::Utils::slurp_file($log, $before);
unlike($text, qr/SSL error: unexpected eof/, 'node 2 saw no SSL unexpected eof from the sessions of node 1');
unlike($text, qr/could not receive data from client/, 'node 2 saw no lost client');

done_testing();
