# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/395_av_stale_session.pl: a session that was opened before the stage of atomic visibility changed takes the new mode at its next transaction
# (issue 101).  kingres.av_set_mode() writes the mode with ALTER DATABASE ... SET, which a backend used to read once, at the start of its session:
# a pooled connection kept "off" through record, observe and enforce, wrote no member rows and its reads were never validated.  The test opens
# the sessions first, then stages the database, and follows what the old sessions do: the setting, the member rows of their distributed
# transactions, the validation of their reads, the scope, the way back to off, a rolled back transaction, and a SET of the session itself.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group);
use AvTest qw(av_configure av_enable av_counter);

my ($n1, $n2, $n3) = make_cluster('avs', 3);
my @nodes = ($n1, $n2, $n3);

$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);

my %k;
$k{$_} = [ keys_of_group($n1, 1, $_, 20) ] for (0 .. 2);
my $next = 0;
sub fresh
{
	my ($g) = @_;
	return $k{$g}[$next++];
}

my $setting = q{SELECT current_setting('kingres_shard.atomic_visibility')};
my $scope = q{SELECT current_setting('kingres_shard.atomic_visibility_scope')};

# the sessions that exist before the first stage: a pool
my $old = $n1->background_psql('postgres');
my $old2 = $n1->background_psql('postgres');
my $own = $n1->background_psql('postgres');
is($old->query_safe($setting), 'off', 'the old session starts in off');
is($old2->query_safe($setting), 'off', 'so does the second');
is($own->query_safe($setting), 'off', 'and the third');
$own->query_safe(q{SET kingres_shard.atomic_visibility = 'off'});

sub members
{
	return $n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.dtx_member');
}

# --- record: the old session records its distributed transaction
av_enable('record', 'autocommit', @nodes);
is($old->query_safe($setting), 'record', 'the old session takes record at its next transaction');
{
	my $m = members();
	my ($a, $b) = (fresh(1), fresh(2));
	$old->query_safe("BEGIN; INSERT INTO public.kv VALUES ($a, 'a'); INSERT INTO public.kv VALUES ($b, 'b'); COMMIT;");
	is(members(), $m + 1, 'a distributed transaction of the old session writes its member row');
}

# --- observe and enforce
av_enable('observe', 'autocommit', @nodes);
is($old->query_safe($setting), 'observe', 'observe');
av_enable('enforce', 'autocommit', @nodes);
is($old->query_safe($setting), 'enforce', 'the old session runs in enforce');
is($old2->query_safe($setting), 'enforce', 'so does a session that did nothing in between');
is($own->query_safe($setting), 'off', 'a session that set the setting itself keeps its value');
{
	my $ok = av_counter($n1, 'av_validations_total', 'ok');
	my $plan = $old->query_safe('EXPLAIN (COSTS OFF) SELECT count(*) FROM public.kv');
	like($plan, qr/Atomic visibility: enforce, covered/, 'EXPLAIN in the old session says enforce, covered');
	$old->query_safe('SELECT count(*) FROM public.kv');
	cmp_ok(av_counter($n1, 'av_validations_total', 'ok'), '>', $ok, 'a read of the old session is validated');
	$ok = av_counter($n1, 'av_validations_total', 'ok');
	$own->query_safe('SELECT count(*) FROM public.kv');
	is(av_counter($n1, 'av_validations_total', 'ok'), $ok, 'a read of the session that set off itself is not');
}

# --- the scope
av_enable('enforce', 'statements', @nodes);
is($old->query_safe($scope), 'statements', 'the scope moves with the mode');

# --- a rolled back transaction does not keep the old session from the new value
av_enable('observe', 'autocommit', @nodes);
$old->query_safe('BEGIN; SELECT 1; ROLLBACK;');
is($old->query_safe($setting), 'observe', 'the session in a rolled back transaction takes the mode at its next one');
av_enable('enforce', 'autocommit', @nodes);
{
	my ($stdout, $stderr, $ok) = ('', '', 1);
	$old->query_safe('BEGIN');
	is($old->query_safe($setting), 'enforce', 'the first statement of a transaction takes enforce');
	$old->query_safe('ROLLBACK');
	is($old->query_safe($setting), 'enforce', 'and it stays after the rollback');
}

# --- the mode does not change inside a running transaction
{
	$old2->query_safe('BEGIN');
	is($old2->query_safe($setting), 'enforce', 'transaction started in enforce');
	av_enable('observe', 'autocommit', @nodes);
	is($old2->query_safe($setting), 'enforce', 'a running transaction keeps the mode it began with');
	$old2->query_safe('COMMIT');
	is($old2->query_safe($setting), 'observe', 'the next transaction takes the new one');
}

# --- the way back to off
av_enable('record', 'autocommit', @nodes);
av_enable('off', 'autocommit', @nodes);
is($old->query_safe($setting), 'off', 'back to off reaches the old session too');

$_->quit for ($old, $old2, $own);
$_->stop for @nodes;
done_testing();
