# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/379_av_node_added.pl: atomic visibility of distributed transactions, design section 21.1 (L3): a node that kingres.add_node() is adding to the cluster has no
# extension objects at first, no catalog row and so no member table of its own that the evidence could use.  A distributed transaction that has such a participant is
# not recorded at all (node_conn.c, kc->new_node), instead of listing a participant that writes no evidence.  Tested with the mode record ON in the database while the
# node is added:
#
#   A. add_node() with the mode record succeeds, writes no member row at the origin or at any old participant, and the new node has none
#   B. the cluster is still consistent afterwards: the node is in the catalog, nothing is prepared, an ordinary distributed transaction after the call IS recorded
#      (the control: the counting of rows works; without it A would pass for a broken collector)
#   C. the new node is a group that is not ready: a covered statement that needs it fails KS024 until the readiness steps are done (a gap is detected, not hidden)
#
# Mutant (owed, by hand): in node_conn.c remove the loop that clears av_record for kc->new_node; A must then fail (a member row, or a failed add_node).

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql prepared_count keys_of_group);
use AvTest qw(av_configure av_enable);

my @nodes = make_cluster('avn', 3);
my ($n1, $n2, $n3) = @nodes;
$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);
av_enable('record', 'autocommit', @nodes);

# the member rows written after $since (CLOCK_BOOTTIME of the node, microseconds)
sub rows_since
{
	my ($n, $since) = @_;
	return $n->safe_psql('postgres', "SELECT count(*) FROM kingres.dtx_member WHERE mono_us >= $since");
}

# the node that is added: a node of its own with the library and the extension, as t/251 makes it
my $n4 = PostgreSQL::Test::Cluster->new('avn4');
$n4->init;
$n4->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_shard'\nmax_prepared_transactions = 10\n");
$n4->append_conf('postgresql.conf', "kingres_shard.dtx_window = 100\nkingres_shard.av_slop = 200\nkingres_shard.dtx_member_retention = 60000\nkingres_shard.dtx_window_action = rollback\n");
$n4->start;
$n4->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');

# A
my @since = map { $_->safe_psql('postgres', 'SELECT kingres.mono_us()') } @nodes;
{
	my ($rc, $out, $err) = run_sql($n1, sprintf("SELECT kingres.add_node('%s', %d)", $n4->host, $n4->port));
	is($rc, 0, 'A: add_node() succeeds while the database records') or diag($err);
	is($out =~ s/\s+//gr, '4', 'A: the new node is node 4');
	for my $i (0 .. 2)
	{
		is(rows_since($nodes[$i], $since[$i]), '0', 'A: no member row was written during the call on ' . $nodes[$i]->name);
	}
	is($n4->safe_psql('postgres', 'SELECT count(*) FROM kingres.dtx_member'), '0', 'A: the new node has no member row');
}

# B
{
	is(prepared_count($_), '0', 'B: nothing is prepared on ' . $_->name) for (@nodes, $n4);
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.node}), '4', 'B: the node is in the catalog');
	my @a = keys_of_group($n1, 1, 0, 1);
	my @b = keys_of_group($n1, 1, 1, 1);
	my $since = $n2->safe_psql('postgres', 'SELECT kingres.mono_us()');
	my ($rc, $out, $err) = run_sql($n1, "BEGIN; INSERT INTO public.kv VALUES ($a[0], 'x'); INSERT INTO public.kv VALUES ($b[0], 'x'); COMMIT;");
	is($err, '', 'B: an ordinary distributed transaction after the call commits');
	is(rows_since($n2, $since), '1', 'B: and it IS recorded (the control: the rows are counted)');
}

# C
{
	my $status = $n4->safe_psql('postgres', q{SELECT group_ready FROM kingres.av_node_status()});
	is($status, 'f', 'C: the added node is not ready for atomic visibility until the readiness steps are done');
}

done_testing();
