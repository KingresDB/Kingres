# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# t/400_enforce_absent.pl: "enforce" is not a value of kingres_shard.serializable_across_groups in this release (issue 99, ADR 0085).
# PostgreSQL itself treats it as any unknown word: SQL is refused, and a configuration file or a stored role setting that holds it draws a
# warning and leaves the default, warn, in force.

use strict;
use warnings FATAL => 'all';
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

my $NAME = 'kingres_shard.serializable_across_groups';
my $BAD = qr/invalid value for parameter "\Q$NAME\E": "enforce"/;

my $node = PostgreSQL::Test::Cluster->new('ea');
$node->init;
$node->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_shard'");
$node->start;
$node->safe_psql('postgres', 'CREATE ROLE app LOGIN');

sub run
{
	my ($sql, %extra) = @_;
	my ($out, $err);
	my $rc = $node->psql('postgres', $sql, stdout => \$out, stderr => \$err, %extra);
	return ($rc, $out, $err);
}
sub show { return $node->safe_psql('postgres', "SHOW $NAME"); }

is($node->safe_psql('postgres', "SELECT array_to_string(enumvals, ',') FROM pg_settings WHERE name = '$NAME'"),
	'allow,warn,refuse', 'the values are those of 0.5.6');
is($node->safe_psql('postgres', q{SELECT count(*) FROM pg_settings WHERE name ~ '^kingres_shard\.(cross_group|xg_)'}),
	'0', 'no setting of the mode is left');

for my $sql (
	"SET $NAME = 'enforce';",
	"SELECT set_config('$NAME', 'enforce', false);",
	"ALTER ROLE app SET $NAME = 'enforce';",
	"ALTER DATABASE postgres SET $NAME = 'enforce';",
	"ALTER SYSTEM SET $NAME = 'enforce';")
{
	my (undef, undef, $err) = run($sql);
	like($err, $BAD, "refused: $sql");
}
{
	local $ENV{PGOPTIONS} = "-c $NAME=enforce";
	my ($rc, undef, $err) = run('SELECT 1;');
	like($err, $BAD, 'refused: the options of a connection');
}
is($node->safe_psql('postgres', 'SELECT count(*) FROM pg_db_role_setting'), '0', 'nothing was stored');

# a configuration file that holds the value: the server starts, warns and keeps the default
$node->stop;
$node->append_conf('postgresql.conf', "$NAME = 'enforce'");
my $from = -s $node->logfile;
$node->start;
ok($node->log_contains(qr/WARNING: .*$BAD/, $from), 'postgresql.conf: the start logs a warning');
is(show(), 'warn', 'postgresql.conf: the default is in force');
$node->reload;
is(show(), 'warn', 'postgresql.conf: still the default after a reload');

# a value stored for a role (written into the catalog, ALTER refuses it): the login works with the default
$node->safe_psql('postgres', qq{
	SET allow_system_table_mods = on;
	INSERT INTO pg_db_role_setting SELECT 0, oid, ARRAY['$NAME=enforce'] FROM pg_authid WHERE rolname = 'app';
});
{
	my ($rc, $out, $err) = run("SHOW $NAME;", extra_params => [ '-U', 'app' ]);
	is($out, 'warn', 'a stored role setting: the login works with the default');
	like($err, $BAD, 'a stored role setting: the session is warned');
}

done_testing();
