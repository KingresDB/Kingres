# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/402_xg_move.pl: the cut-over of a bucket move is a cross-group transaction of the enforce mode (issue 99, ADR 0085, section 6.7 item 4 of the design):
# it takes the gates of the source and the target group, so it waits for a cross-group transaction that holds one of them, and a cross-group transaction
# whose snapshot is older than the cut-over fails with 40001 when it reaches the group.  Three nodes, group g on node g + 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql start_psql finish_psql wait_waiter);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgm', 'enforce', logical => 1);
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
sub owner { return $n1->safe_psql('postgres', "SELECT group_id FROM kingres.bucket_map WHERE colocation_id = 1 AND bucket = $_[0]"); }
sub epoch { return $_[0]->safe_psql('postgres', 'SELECT epoch FROM kingres.xg_gate'); }

# a bucket of group 1 and a key in it

my $kb = $n1->safe_psql('postgres', "SELECT bucket FROM kingres.bucket_map WHERE colocation_id = 1 AND group_id = 1 ORDER BY bucket LIMIT 1");
is(owner($kb), '1', 'the bucket to move belongs to group 1');

# --- the cut-over waits for a gate holder, then goes through --------------------------------------------------------------------------
{
	my $holder = sess($n1);
	my ($o, $e) = xq($holder, "$SER $HINT SELECT count(*) FROM public.kv WHERE id IN ($k->{1}[0], $k->{2}[0]);");
	is($e, '', 'a cross-group transaction holds the gates of the groups 0, 1 and 2');
	my $e1 = epoch($n2);
	my $mv = start_psql($n1, "SET kingres_shard.serializable_across_groups = 'enforce'; SELECT kingres.move_bucket(1, $kb, 2) > 0");
	sleep 3;
	is(owner($kb), '1', 'while the gates are held the bucket is not moved');
	($o, $e) = xq($holder, 'COMMIT;');
	is($e, '', 'the holder commits');
	my ($out, $err) = finish_psql($mv);
	is(owner($kb), '2', 'the move goes through once the gates are free') or diag("out=$out err=$err");
	cmp_ok(epoch($n2), '>', $e1, 'the cut-over counted itself in the epoch of the source group');
	cmp_ok(epoch($n3), '>', 0, 'and of the target group');
	$holder->quit;
}

# --- a snapshot that is older than the cut-over fails at the gate ---------------------------------------------------------------------
{
	my $kb2 = $n1->safe_psql('postgres', "SELECT bucket FROM kingres.bucket_map WHERE colocation_id = 1 AND group_id = 1 ORDER BY bucket DESC LIMIT 1");
	my $x = sess($n1);
	my ($o, $e) = xqs($x, "$SER SELECT count(*) FROM public.kv WHERE id = $k->{2}[0];");
	is($e, '', 'a SERIALIZABLE transaction reads one group (its snapshot there is taken, no gate)');
	$n1->safe_psql('postgres', "SET kingres_shard.serializable_across_groups = 'enforce'; SELECT kingres.move_bucket(1, $kb2, 2)");
	($o, $e) = xqs($x, "SELECT count(*) FROM public.kv WHERE id = $k->{0}[0];");
	like($e, qr/could not serialize access/, 'it fails with 40001 when it becomes cross-group after a cut-over that targeted its group') or diag("o=$o e=$e");
	xq($x, 'ROLLBACK;');
	$x->quit;
}

# --- the mode of the session that runs the move does not matter (M1 of the review): with warn the cut-over still takes the gates and counts itself ---------
{
	$_->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = 'warn'") for @$nodes;
	my $e2 = epoch($n2);
	my $kb3 = $n1->safe_psql('postgres', "SELECT bucket FROM kingres.bucket_map WHERE colocation_id = 1 AND group_id = 1 ORDER BY bucket LIMIT 1");
	$n1->safe_psql('postgres', "SELECT kingres.move_bucket(1, $kb3, 2)");
	cmp_ok(epoch($n2), '>', $e2, 'with warn on the session of the move the cut-over still counts itself in the epoch (the gates are taken whatever the mode)');
}

done_testing();
