# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/AvTest.pm: what the tests of atomic visibility (t/371 to t/373) share: the settings of the nodes and the steps that kingresd takes to make a cluster ready
# for a mode (the same settings on every node, the cluster state pushed, every group marked ready), done by hand.

package AvTest;

use strict;
use warnings FATAL => 'all';
use Exporter 'import';
use PostgreSQL::Test::Utils;
use Test::More;

our @EXPORT_OK = qw(av_configure av_enable av_counter av_wait_ready);

# The settings of every node: a short window and retention, and a slop that a loopback acquisition always meets.
sub av_configure
{
	my (@nodes) = @_;
	for my $n (@nodes)
	{
		$n->append_conf('postgresql.conf', "kingres_shard.dtx_window = 100\nkingres_shard.av_slop = 200\nkingres_shard.dtx_member_retention = 2000\nkingres_shard.dtx_window_action = rollback\n");
		$n->reload;
	}
}

# Put every node in the mode (and scope), push the cluster state with the hash of the settings in force, mark every group ready and wait until each node
# reports ready for longer than the slop and not young.  The steps of kingresd's task, without its checks.
our $catalog_version = 0;

sub av_enable
{
	my ($mode, $scope, @nodes) = @_;
	$catalog_version++;
	for my $n (@nodes)
	{
		$n->safe_psql('postgres', "SELECT kingres.av_set_mode('$mode', '$scope')");
	}
	for my $n (@nodes)
	{
		my $hash = $n->safe_psql('postgres', q{SELECT kingres.internal_av_settings_hash(true, kingres.internal_av_setting('kingres_shard.dtx_window'),
			kingres.internal_av_setting('kingres_shard.av_slop'), kingres.internal_av_setting('kingres_shard.dtx_member_retention'),
			current_setting('kingres_shard.dtx_window_action'))});
		$n->safe_psql('postgres', "SELECT kingres.av_push_cluster(true, '$hash', $catalog_version, 'tested')");
		$n->safe_psql('postgres', q{SELECT kingres.av_set_ready(true, 'tested')});
	}
	av_wait_ready(@nodes);
}

sub av_wait_ready
{
	my (@nodes) = @_;
	for my $n (@nodes)
	{
		$n->poll_query_until('postgres', q{SELECT group_ready AND cluster_ready AND ready_age_ms > 250 AND NOT young AND NOT clock_anomaly FROM kingres.av_node_status()})
		  or BAIL_OUT('a node did not become ready: ' . $n->name);
		# the watcher of atomic visibility runs (its entry point was once missing from the exported symbols of the library: the worker died at every start and the nodes still looked ready)
		# (the worker has no database connection, so pg_stat_activity does not list it: the log of the node must not show that the library does not export its entry point; a worker that exits at a shutdown is normal)
		BAIL_OUT('the watcher of atomic visibility cannot start (its entry point is not exported) on ' . $n->name)
		  if PostgreSQL::Test::Utils::slurp_file($n->logfile) =~ /could not find function "kingres_shard_av_watch_main"/;
	}
}

# one counter of kingres.av_metrics() (name, and the label value when there is one)
sub av_counter
{
	my ($node, $name, $label) = @_;
	my $where = defined $label ? " AND labels::text LIKE '%$label%'" : '';
	return $node->safe_psql('postgres', "SELECT COALESCE(sum(value), 0)::bigint FROM kingres.av_metrics() WHERE name = '$name'$where");
}

1;
