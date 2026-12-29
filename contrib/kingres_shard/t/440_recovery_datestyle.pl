# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# Recovery of prepared transactions when the database has a DateStyle that
# writes the day first ('German, DMY', 'SQL, DMY').  Recovery reads the time
# of kingres.dtx_epoch on the origin and sends it to the other nodes, whose
# sessions read dates as ISO, MDY: the text must not depend on the settings of
# the origin, or no node can list its prepared transactions and every in-doubt
# transaction stays prepared.  The in-doubt transactions are real ones, made
# with the crash windows of 008_twophase.pl, and are resolved by the function
# and by the background worker.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group run_sql prepared_count
  wait_prepared_count);

my ($n1, $n2, $n3) = make_cluster('ds', 3);
my @nodes = ($n1, $n2, $n3);

$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');

my %k;
$k{$_} = [ keys_of_group($n1, 1, $_, 24) ] for (0 .. 2);
my $next = 0;
sub fresh_keys { my @keys = map { $k{$_}[$next] } (0 .. 2); $next++; return @keys; }

sub count_of
{
	return $n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE id = $_[0]");
}

# The origin dies at the fault point and is started again, which leaves the
# parts on the two other nodes prepared.
sub crash_scenario
{
	my ($origin, $point, @keys) = @_;
	my ($rc, $out, $err) = run_sql($origin,
		"SET kingres_shard.fault_injection = '$point:kill';\n"
		  . "BEGIN; INSERT INTO public.kv VALUES ($keys[0], 'a'); INSERT INTO public.kv VALUES ($keys[1], 'b'); INSERT INTO public.kv VALUES ($keys[2], 'c'); COMMIT;");
	isnt($rc, 0, "the origin dies at $point");
	$origin->stop('immediate', fail_ok => 1);
	$origin->start;
}

sub in_doubt
{
	my ($origin) = @_;
	return join('', map { prepared_count($_) } grep { $_->name ne $origin->name } @nodes);
}

# after_prepare leaves a transaction to roll back, after_commit one to commit.
sub resolved_by_function
{
	my ($label, $point, $rows) = @_;
	my @keys = fresh_keys();
	crash_scenario($n1, $point, @keys);
	is(in_doubt($n1), '11', "$label: in doubt on nodes 2 and 3");
	my ($rc, $out, $err) = run_sql($n1, 'SELECT kingres.recover_prepared_transactions()');
	is($out, '2', "$label: the function resolves both");
	unlike($err, qr/could not list|out of range/, "$label: every node was listed");
	is(in_doubt($n1), '00', "$label: nothing is left prepared");
	is(count_of($_), $rows, "$label: key $_ has $rows row(s)") for @keys;
}

# The worker of node 2.  (The worker of the map group primary also recovers
# through a session to itself, which reads ISO; other nodes have no such path.)
sub set_interval
{
	my ($seconds) = @_;
	$n2->append_conf('postgresql.conf', "kingres_shard.recovery_interval = $seconds\n");
	$n2->reload;
}

sub resolved_by_worker
{
	my ($label, $point, $rows) = @_;
	my @keys = fresh_keys();
	# The worker is off while the transaction is made, so that it is seen in doubt.
	crash_scenario($n2, $point, @keys);
	is(in_doubt($n2), '11', "$label: in doubt on nodes 1 and 3");
	my $offset = -s $n2->logfile;
	set_interval(1);
	{
		local $PostgreSQL::Test::Utils::timeout_default = 20;
		ok(wait_prepared_count($n1, 0), "$label: the worker resolved node 1");
		ok(wait_prepared_count($n3, 0), "$label: the worker resolved node 3");
	}
	set_interval(0);
	sleep 2;
	ok(!$n2->log_contains(qr/could not list the prepared transactions/, $offset),
		"$label: the worker listed every node");
	is(count_of($_), $rows, "$label: key $_ has $rows row(s)") for @keys;
}

sub set_database
{
	my ($setting) = @_;
	$_->safe_psql('postgres', "ALTER DATABASE postgres SET $setting") for @nodes;
}

# A day of the month above 12: read month first, it is an error.
$_->safe_psql('postgres', "UPDATE kingres.dtx_epoch SET old_format_until = '2026-01-25 12:00:00.123456+00'")
  for @nodes;

foreach my $style ('German, DMY', 'SQL, DMY')
{
	set_database("datestyle = '$style'");
	is($n1->safe_psql('postgres', 'SHOW datestyle'), $style, "the database has DateStyle $style");
	resolved_by_function("$style, function, rollback", 'after_prepare', '0');
	resolved_by_function("$style, function, commit", 'after_commit', '1');
	resolved_by_worker("$style, worker, rollback", 'after_prepare', '0');
	resolved_by_worker("$style, worker, commit", 'after_commit', '1');
}

# Neither the time zone nor a search_path with functions and operators of the
# same names as the ones used changes the answer.  A name of the form that 0.4
# used is resolved only when it was prepared before old_format_until, so this
# also checks that the time arrives as it is, infinity and -infinity included.
$n1->safe_psql('postgres', q{
	CREATE SCHEMA hostile;
	CREATE FUNCTION hostile.to_json(timestamptz) RETURNS json LANGUAGE sql AS $$SELECT '"nonsense"'::json$$;
	CREATE FUNCTION hostile.nonsense(json, text[]) RETURNS text LANGUAGE sql AS $$SELECT 'nonsense'$$;
	CREATE OPERATOR hostile.#>> (LEFTARG = json, RIGHTARG = text[], FUNCTION = hostile.nonsense);
});
$n1->safe_psql('postgres', 'ALTER DATABASE postgres SET datestyle = \'German, DMY\'');
$n1->safe_psql('postgres', "ALTER DATABASE postgres SET timezone = 'Asia/Kolkata'");
$n1->safe_psql('postgres', 'ALTER DATABASE postgres SET search_path = hostile, pg_catalog, public');

my $id = 0;
foreach my $case (
	[ "'2099-01-25 12:00:00+00'", 1, 'a time ahead' ],
	[ "'infinity'", 1, 'infinity' ],
	[ "'-infinity'", 0, '-infinity' ],
	[ "'2000-01-25 12:00:00+00'", 0, 'a time passed' ])
{
	my ($until, $resolved, $label) = @$case;
	my ($key) = $k{1}[ $next++ ];
	# A transaction number that no backend has: it is over.
	my $gid = "kingres_1_999_400000000" . (++$id) . "_2";
	$n1->safe_psql('postgres', "UPDATE kingres.dtx_epoch SET old_format_until = $until");
	$n2->safe_psql('postgres',
		"SET kingres_shard.enable_routing = off; BEGIN; INSERT INTO public.kv VALUES ($key, 'old'); PREPARE TRANSACTION '$gid'");
	my ($rc, $out, $err) = run_sql($n1, 'SELECT kingres.recover_prepared_transactions()');
	is($out, $resolved, "old-format name, $label: resolved $resolved");
	unlike($err, qr/could not list|out of range/, "old-format name, $label: every node was listed");
	$n2->safe_psql('postgres', "ROLLBACK PREPARED '$gid'") unless $resolved;
	is(prepared_count($n2), '0', "old-format name, $label: nothing is left prepared");
}

done_testing();
