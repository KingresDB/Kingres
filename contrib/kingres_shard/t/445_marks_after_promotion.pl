# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/445_marks_after_promotion.pl
#
# The new primary of a participant group must not remove the marks of the
# transactions (kingres.dtx_applied) before their origins have compared them with
# their decisions.  The marks are kept for decision_retention and a minute, and the
# failover itself takes up that minute: the first recovery pass of the promoted
# server removed marks that an origin still needed, and the origin then recorded
# transactions that were there as lost (participant_lost).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group make_standby register_standby
  wait_catchup promote_standby);

my ($n1, $n2, $n3) = make_cluster('mp', 3, replication => 1);
$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
my $s3 = make_standby($n3, 'mp_s3');
my $id = register_standby($n1, $s3, 2);
wait_catchup($n3, $s3);
my ($ka) = keys_of_group($n1, 1, 0, 1);
my ($kc) = keys_of_group($n1, 1, 2, 1);
$n1->safe_psql('postgres', "BEGIN; INSERT INTO public.kv VALUES ($ka, 'a'); INSERT INTO public.kv VALUES ($kc, 'c'); COMMIT;");
is($n1->safe_psql('postgres', 'SELECT count(*) > 0 FROM kingres.dtx_log WHERE node_id = 3'), 't', 'the origin keeps its decision about node 3');

# The time that passes until the failover is over: the marks are older than decision_retention (300 s) and a minute.
$n3->safe_psql('postgres', q{UPDATE kingres.dtx_applied SET applied_at = applied_at - interval '400 seconds';
	INSERT INTO kingres.dtx_applied VALUES ('kingres_h_very_old', now() - interval '5 hours')});
wait_catchup($n3, $s3);
$n3->stop('immediate');
promote_standby($s3);

# The pass that the recovery worker of the promoted server makes before the origin has looked.
$s3->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
is($s3->safe_psql('postgres', "SELECT count(*) FROM kingres.dtx_applied WHERE gid = 'kingres_h_very_old'"), '0', 'a mark of hours ago is removed');
$n1->safe_psql('postgres', "SELECT kingres.promote_node($id)");
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
is($s3->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id = $kc"), '1', 'the new primary has the part');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.dtx_incident'), '0', 'and the origin does not record it as lost');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.dtx_log WHERE node_id = 3'), '0', 'the decisions about the old primary were compared and forgotten');

# An hour after the promotion the usual time holds again.  (The comparison itself leaves a new mark.)
my $old_marks = q{SELECT count(*) FROM kingres.dtx_applied WHERE applied_at < now() - interval '360 seconds'};
isnt($s3->safe_psql('postgres', $old_marks), '0', 'the old marks are still there');
my @history = glob($s3->data_dir . '/pg_wal/*.history');
is(scalar(@history), 1, 'the promotion wrote one history file');
utime(time() - 7200, time() - 7200, @history) or die "utime: $!";
$s3->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
is($s3->safe_psql('postgres', $old_marks), '0', 'and are removed when the promotion is more than an hour ago');

done_testing();
