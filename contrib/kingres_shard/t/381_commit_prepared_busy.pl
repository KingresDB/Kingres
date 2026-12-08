# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/381_commit_prepared_busy.pl (the number is a placeholder until the merge)
#
# The second phase of a distributed commit (node_conn.c, postcommit) tells every participant COMMIT PREPARED and then answers the client.  When another backend
# is finishing the same prepared transaction at that moment (the recovery worker commits a participant of a decided transaction without waiting for the
# origin), PostgreSQL answers "prepared transaction ... is busy" to the second one.  The origin used to take that for a failure: a WARNING, "recovery will
# commit it", and the client got COMMIT while the part at the participant was still prepared, invisible, for as long as the other backend needed (about 40 ms
# under load in the harness of phase 8: a retire was acknowledged and eleven reads that began after it still saw one of its rows).
#
# Made deterministic: the participant (node 3, group 2) has a synchronous standby; the origin is held after its local commit (fault point after_commit) with
# the participant prepared; the standby is stopped and a second session of the participant runs COMMIT PREPARED for the gid, which waits for the standby while
# it holds the prepared transaction.  The origin is released: its COMMIT PREPARED answers "busy".  The second session is cancelled after two seconds.
#
#   A. the commit of the client does not return while the other backend holds the gid (it returned at once with a WARNING before the change)
#   B. when it returns there is no WARNING about a prepared transaction, and nothing is prepared on the participant
#   C. both rows are visible from every node at that moment (read-after-acknowledgement)
#
# Mutant (done by hand): in node_conn.c commit_prepared_wait_busy given a wait bound of 0 (it returns false at once, so the old behaviour): A and B fail (the client is answered at once, with the WARNING).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time);
use KingresShardTest qw(make_cluster keys_of_group make_standby
  register_standby wait_catchup set_sync wait_for_fault_file start_psql finish_psql);

my ($n1, $n2, $n3) = make_cluster('cpb', 3, replication => 1);
$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
my $s3 = make_standby($n3, 'cpb_s3');
register_standby($n1, $s3, 2);
set_sync($n3, $s3);
wait_catchup($n3, $s3);
my ($ka) = keys_of_group($n1, 1, 0, 1);
my ($kc) = keys_of_group($n1, 1, 2, 1);

my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_cpb_$$";
append_to_file($gate, 'x');
my $w = start_psql($n1, "SET kingres_shard.fault_injection = 'after_commit:wait:$gate'; BEGIN; "
	. "INSERT INTO public.kv VALUES ($ka, 'a'); INSERT INTO public.kv VALUES ($kc, 'c'); COMMIT;");
ok(wait_for_fault_file("$gate.reached", 60), 'the origin is held after its local commit, the participant is prepared');
my $gid = $n3->safe_psql('postgres', 'SELECT gid FROM pg_prepared_xacts');
isnt($gid, '', 'the participant holds the prepared transaction');

$s3->stop;
my $other = start_psql($n3, "COMMIT PREPARED '$gid'");
ok($n3->poll_query_until('postgres', "SELECT count(*) = 1 FROM pg_stat_activity WHERE wait_event = 'SyncRep' AND query LIKE 'COMMIT PREPARED%'"),
	'the other backend holds the prepared transaction, waiting for the standby');

my $t0 = time();
unlink $gate;
select(undef, undef, undef, 2.0);
$w->{h}->pump_nb;
is(${ $w->{out} }, '', 'A: the client of the origin is not answered while the other backend holds the prepared transaction');
$n3->safe_psql('postgres', "SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE wait_event = 'SyncRep' AND query LIKE 'COMMIT PREPARED%'");
$s3->start;
my ($oo, $oe) = finish_psql($other);
my ($out, $err) = finish_psql($w);
my $took = time() - $t0;
cmp_ok($took, '>=', 1.8, "A: the origin returned only after the other backend let go ($took s)");
unlike($err, qr/could not commit prepared transaction/, 'B: no warning that a prepared transaction could not be committed');
is($n3->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '0', 'B: nothing is prepared on the participant');
for my $n ($n1, $n2, $n3)
{
	is($n->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id IN ($ka, $kc)"), '2', 'C: both rows are visible from ' . $n->name);
}

done_testing();
