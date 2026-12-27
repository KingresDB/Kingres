# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# t/400_enforce_absent.pl: the value "enforce" of kingres_shard.serializable_across_groups is not part of this release (issue 99, ADR 0085).
# Asking for it is refused with a message that says so (SET, set_config, ALTER ROLE, ALTER DATABASE, ALTER SYSTEM, the options of a connection);
# a value already stored (postgresql.conf, postgresql.auto.conf, pg_db_role_setting) does not stop the server or a login and works as "refuse".

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group run_sql);

my $NAME = 'kingres_shard.serializable_across_groups';
my $ABSENT = qr/the value "enforce" of \Q$NAME\E is not available in this release/;
my $REFUSED = qr/a SERIALIZABLE transaction cannot work on more than one shard group/;

my ($n1, $n2) = make_cluster('ea', 2);
$_->safe_psql('postgres', 'CREATE ROLE app LOGIN') for ($n1, $n2);
$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val int);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
	GRANT ALL ON public.kv TO app;
});
my @k = map { (keys_of_group($n1, 1, $_, 1))[0] } (0, 1);
$n1->safe_psql('postgres', "INSERT INTO public.kv VALUES ($_, 1)") for @k;
my $cross = "BEGIN ISOLATION LEVEL SERIALIZABLE; SELECT val FROM public.kv WHERE id = $k[0]; SELECT val FROM public.kv WHERE id = $k[1]; COMMIT;";

sub show { return $n1->safe_psql('postgres', "SHOW $NAME", @_); }

is($n1->safe_psql('postgres', "SELECT array_to_string(enumvals, ',') FROM pg_settings WHERE name = '$NAME'"),
	'allow,warn,refuse', 'pg_settings does not list enforce');

for my $sql (
	"SET $NAME = 'enforce';",
	"SET $NAME = 'ENFORCE';",
	"BEGIN; SET LOCAL $NAME = enforce;",
	"SELECT set_config('$NAME', 'enforce', false);",
	"ALTER ROLE app SET $NAME = 'enforce';",
	"ALTER DATABASE postgres SET $NAME = 'enforce';",
	"ALTER SYSTEM SET $NAME = 'enforce';",
	"ALTER SYSTEM SET \"KINGRES_SHARD.Serializable_Across_Groups\" = 'Enforce';")
{
	my (undef, undef, $err) = run_sql($n1, $sql);
	like($err, $ABSENT, "refused: $sql");
}
{
	local $ENV{PGOPTIONS} = "-c $NAME=enforce";
	my (undef, undef, $err) = run_sql($n1, 'SELECT 1;');
	like($err, $ABSENT, 'refused: the options of a connection');
}
is($n1->safe_psql('postgres', 'SELECT count(*) FROM pg_db_role_setting'), '0', 'nothing was stored for a role or a database');
unlike(slurp_file($n1->data_dir . '/postgresql.auto.conf'), qr/enforce/i, 'nothing was written to postgresql.auto.conf');
is(show(), 'warn', 'the setting is still the default');

# ALTER SYSTEM with the other values, and RESET, work as before
$n1->safe_psql('postgres', "ALTER SYSTEM SET $NAME = 'allow'");
$n1->safe_psql('postgres', "ALTER SYSTEM RESET $NAME");

# --- a value that is already in a file: the server starts, and it works as refuse -------------------------------------------------
for my $file ('postgresql.conf', 'postgresql.auto.conf')
{
	my $saved = slurp_file($n1->data_dir . "/$file");
	$n1->stop;
	$n1->append_conf($file, "$NAME = 'enforce'");
	my $from = -s $n1->logfile;
	$n1->start;
	ok($n1->log_contains($ABSENT, $from), "$file: the start logs the warning");
	is(show(), 'refuse', "$file: the server runs with refuse");
	my (undef, undef, $err) = run_sql($n1, $cross);
	like($err, $REFUSED, "$file: a cross-group SERIALIZABLE transaction is refused");
	$n1->reload;
	is(show(), 'refuse', "$file: still refuse after a reload");
	$n1->stop;
	unlink($n1->data_dir . "/$file") or die "unlink: $!";
	append_to_file($n1->data_dir . "/$file", $saved);
	$n1->start;
	is(show(), 'warn', "$file: without the line the default is back");
}

# --- a value stored for a role (written into the catalog, ALTER refuses it): the login works, as refuse ----------------------------
$n1->safe_psql('postgres', qq{
	SET allow_system_table_mods = on;
	INSERT INTO pg_db_role_setting SELECT 0, oid, ARRAY['$NAME=enforce'] FROM pg_authid WHERE rolname = 'app';
});
{
	my (undef, $out, $err) = run_sql($n1, "SHOW $NAME;", extra_params => ['-U', 'app']);
	is($out, 'refuse', 'a stored role setting: the login works and runs with refuse');
	like($err, $ABSENT, 'a stored role setting: the session is warned');
	(undef, undef, $err) = run_sql($n1, $cross, extra_params => ['-U', 'app']);
	like($err, $REFUSED, 'a stored role setting: a cross-group SERIALIZABLE transaction is refused');
}

done_testing();
