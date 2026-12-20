# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# A backend that is terminated while a distributed transaction is prepared on the other nodes
# rolls the prepared transactions back when it exits.  The node connections are closed at the very
# end of the exit (an on_proc_exit callback), after the abort of the transaction has used them;
# closed earlier, the abort could not send ROLLBACK PREPARED and the transaction stayed prepared,
# holding its locks, until recovery.  Recovery is off in this test (recovery_interval 0).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group prepared_count wait_prepared_count);

my ($n1, $n2, $n3) = make_cluster('er', 3);
$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
my ($k1) = keys_of_group($n1, 1, 1, 1);
my ($k2) = keys_of_group($n1, 1, 2, 1);

my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_$$";
append_to_file($gate, 'x');
my $h = $n1->background_psql('postgres', on_error_stop => 0);
my $pid = $h->query('SELECT pg_backend_pid()');
chomp $pid;
$h->query_until(qr/started/,
	"SET kingres_shard.fault_injection = 'after_prepare:wait:$gate';\n"
	  . "BEGIN; INSERT INTO public.kv VALUES ($k1, 'a'); INSERT INTO public.kv VALUES ($k2, 'b');\n"
	  . "\\echo started\nCOMMIT;\n");
ok(wait_prepared_count($n2, 1) && wait_prepared_count($n3, 1),
	'the transaction is prepared on nodes 2 and 3 and the origin waits');

$n1->safe_psql('postgres', "SELECT pg_terminate_backend($pid)");
ok(wait_prepared_count($n2, 0), 'node 2: the prepared transaction is rolled back when the backend exits');
ok(wait_prepared_count($n3, 0), 'node 3: the prepared transaction is rolled back when the backend exits');
unlink $gate;
is($n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id IN ($k1, $k2)"), '0',
	'nothing of the transaction is visible');
eval { $h->quit };

done_testing();
