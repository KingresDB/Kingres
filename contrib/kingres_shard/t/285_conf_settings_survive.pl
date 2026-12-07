# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/285_conf_settings_survive.pl: the settings of kingres_shard that are defined late in _PG_init (the scan, the sketch count, the
# schema settings, the fault injection) keep a value written in postgresql.conf or by ALTER SYSTEM across a restart.  The prefix is
# reserved after every setting is defined; reserved before, the value of a setting defined later was removed at start ("invalid
# configuration parameter name ... removing it").

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_node);

my %conf = (
	'kingres_shard.scan_fetch_size' => ['123', '123'],
	'kingres_shard.count_distinct_mode' => ['approximate', 'approximate'],
	'kingres_shard.add_node_batch_statements' => ['7', '7'],
	'kingres_shard.enable_schema_routing' => ['off', 'off'],
	'kingres_shard.catalog_incremental' => ['off', 'off'],
	'kingres_shard.max_distributed_schemas' => ['77', '77'],
	'kingres_shard.distribute_new_schemas' => ['on', 'on'],
	'kingres_shard.schema_placement_group' => ['3', '3'],
	'kingres_shard.fault_injection' => ['nopoint:error', 'nopoint:error'],
	'kingres_shard.serializable_across_groups' => ['refuse', 'refuse'],
);
my $extra = join('', map { "$_ = '$conf{$_}[0]'\n" } sort keys %conf);
my $node = make_node('cs', extra => $extra);

sub check
{
	my ($label) = @_;
	for my $name (sort keys %conf)
	{
		is($node->safe_psql('postgres', "SELECT current_setting('$name')"), $conf{$name}[1], "$label: $name");
	}
}
check('first start');
$node->restart;
check('after a restart');

# ALTER SYSTEM (postgresql.auto.conf) is read the same way
$node->safe_psql('postgres', "ALTER SYSTEM SET kingres_shard.scan_fetch_size = 321");
$node->safe_psql('postgres', "ALTER SYSTEM SET kingres_shard.add_node_batch_statements = 9");
$node->restart;
is($node->safe_psql('postgres', "SELECT current_setting('kingres_shard.scan_fetch_size')"), '321', 'ALTER SYSTEM scan_fetch_size survives a restart');
is($node->safe_psql('postgres', "SELECT current_setting('kingres_shard.add_node_batch_statements')"), '9', 'ALTER SYSTEM add_node_batch_statements survives a restart');

my $log = PostgreSQL::Test::Utils::slurp_file($node->logfile);
unlike($log, qr/invalid configuration parameter name "kingres_shard\./, 'the log has no removed setting');

done_testing();
