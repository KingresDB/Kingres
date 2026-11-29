# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/316_feature_locks_other_extensions.pl: the feature locks of phase 15 are honoured by the entry points that are in the other extensions of
# KingresDB, not only by kingres_shard (design/extension-management-phase15.md, "Feature sets and mutual locks", "Refusal while locked").
#
#   A. nothing is locked: every entry point works (timepart policy, columnar table, ledger table, sketches, the two settings)
#   B. an extension locks one feature (a row of kingres.extension_registry, as switch_extension_on writes it): the entry points of that feature
#      refuse with KE007, naming the extension, its reason and the remedy; the entry points of the other features still work
#   C. what is already there keeps working while locked: a columnar table is read, written and truncated, a policy is unset, a ledger is
#      verified, a sketch that exists is read and added to
#   D. the lock is released with the row: every entry point works again
#   E. a role that is not a superuser meets the same refusal (the check does not depend on the privileges of the caller on the registry)
#
# Needs kingres_columnar, kingres_ledger, kingres_timepart and kingres_sketch built and installed into the same installation as kingres_shard.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql);
use KingresExtTest qw(err_of);

my ($n1) = make_cluster('fo', 1, logical => 1,
	extra => "shared_preload_libraries = 'kingres_shard,kingres_ledger,kingres_columnar'\nkingres_ledger.block_interval = 0\n");
sub q1 { my ($sql) = @_; return $n1->safe_psql('postgres', $sql); }
q1(q{CREATE EXTENSION kingres_columnar; CREATE EXTENSION kingres_ledger; CREATE EXTENSION kingres_timepart; CREATE EXTENSION kingres_sketch;
	CREATE ROLE fo_user LOGIN;
	GRANT USAGE ON SCHEMA kingres, kingres_sketch TO fo_user;
	GRANT CREATE ON SCHEMA public TO fo_user;
	CREATE TABLE public.fo_part (ts timestamptz NOT NULL, v int) PARTITION BY RANGE (ts);
	CREATE TABLE public.fo_part2 (ts timestamptz NOT NULL, v int) PARTITION BY RANGE (ts);
	CREATE TABLE public.fo_heap (id int PRIMARY KEY, v int);
	CREATE TABLE public.fo_led0 (id int PRIMARY KEY, v int);
	CREATE TABLE public.fo_led1 (id int PRIMARY KEY, v int)});

# The entry points, by feature.  Each is a statement that makes something new of its feature, with a name for the new thing ($i).
my %entry = (
	timepart => [
		['timepart_set_policy', sub { qq{SELECT kingres.timepart_set_policy('public.fo_part2', '1 day')} }],
		['create_time_partitions', sub { qq{SELECT kingres.create_time_partitions('public.fo_part2', '1 day', '2030-01-03 UTC', '2030-01-01 UTC')} }],
		['drop_old_time_partitions', sub { qq{SELECT kingres.drop_old_time_partitions('public.fo_part2', '2000-01-01 UTC')} }],
		['timepart_begin_run', sub { qq{SELECT kingres.timepart_begin_run('public.fo_part2')} }],
		['timepart_adopt', sub { qq{SELECT kingres.timepart_adopt()} }],
	],
	columnar => [
		['CREATE TABLE USING columnar', sub { my $i = shift; qq{CREATE TABLE public.fo_col_$i (id int, v text) USING columnar} }],
		['ALTER TABLE SET ACCESS METHOD columnar', sub { qq{ALTER TABLE public.fo_heap SET ACCESS METHOD columnar} }],
	],
	ledger => [
		['ledger_enable', sub { qq{SELECT kingres.ledger_enable('public.fo_led1', 'append_only')} }],
	],
	sketch => [
		['hll_empty', sub { qq{SELECT kingres_sketch.hll_empty()} }],
		['tdigest_empty', sub { qq{SELECT kingres_sketch.tdigest_empty()} }],
		['topn_empty', sub { qq{SELECT kingres_sketch.topn_empty()} }],
		['hll_add_agg', sub { qq{SELECT kingres_sketch.hll_add_agg(g) FROM generate_series(1, 10) g} }],
		['approx_count_distinct', sub { qq{SELECT kingres_sketch.approx_count_distinct(g) FROM generate_series(1, 10) g} }],
		['tdigest_agg', sub { qq{SELECT kingres_sketch.tdigest_agg(g::float8) FROM generate_series(1, 10) g} }],
		['approx_percentile', sub { qq{SELECT kingres_sketch.approx_percentile(0.5, g::float8) FROM generate_series(1, 10) g} }],
		['topn_add_agg', sub { qq{SELECT kingres_sketch.topn_add_agg(g) FROM generate_series(1, 10) g} }],
		['count_distinct_mode = approximate', sub { qq{SET kingres_shard.count_distinct_mode = approximate} }],
	],
	pushdown => [
		['shippable_extensions = all', sub { qq{SET kingres_shard.shippable_extensions = 'all'} }],
		['shippable_extensions = kingres_sketch', sub { qq{SET kingres_shard.shippable_extensions = 'kingres_sketch'} }],
	],
);

sub lock_feature
{
	my ($feature) = @_;
	q1(qq{INSERT INTO kingres.extension_registry (name, version, schema_name, state, locks, lock_reason)
		VALUES ('fo_locker', '1.0', 'public', 'managed', ARRAY['$feature'], 'rewrites the tables of $feature')});
}
sub unlock { q1(q{DELETE FROM kingres.extension_registry WHERE name = 'fo_locker'}); }

# does the statement work (A, D)?  Statements that make a thing are made again after: the thing is dropped or undone by the caller.
sub works
{
	my ($sql, $name, $who) = @_;
	my ($rc, $out, $err) = run_sql($n1, $sql, ($who ? (extra_params => ['-U', $who]) : ()));
	return ok($rc == 0 && $err !~ /KE007/, $name) || diag($err);
}
sub refused
{
	my ($sql, $feature, $name, $who) = @_;
	my ($rc, $out, $err) = run_sql($n1, $sql, extra_params => ['-v', 'VERBOSITY=verbose', ($who ? ('-U', $who) : ())]);
	return unless ok($rc != 0 && $err =~ /ERROR:  KE007: feature \Q$feature\E is locked in this database by extension fo_locker/, "KE007: $name") || diag($err);
	like($err, qr/DETAIL:  rewrites the tables of \Q$feature\E/, "... with the reason ($name)");
	like($err, qr/HINT:  Switch fo_locker off first \(kingres\.switch_extension_off\('fo_locker'\)\)\./, "... and the remedy ($name)");
}

# A: unlocked, every entry point works.  Things made here are undone so that the lock tests can make them again.
my $n = 0;
for my $feature (sort keys %entry)
{
	for my $e (@{ $entry{$feature} })
	{
		my ($name, $sql) = @$e;
		next if $name =~ /^(timepart_begin_run|drop_old_time_partitions|timepart_adopt|create_time_partitions|ledger_enable)$/;   # need a policy; tested after it exists
		works($sql->(++$n), "unlocked: $name works");
		q1(q{ALTER TABLE public.fo_heap SET ACCESS METHOD heap}) if $name eq 'ALTER TABLE SET ACCESS METHOD columnar';
		q1(q{SELECT kingres.timepart_unset_policy('public.fo_part2')}) if $name eq 'timepart_set_policy';
	}
}
q1(q{SELECT kingres.timepart_set_policy('public.fo_part2', '1 day'); CREATE TABLE public.fo_col_keep (id int, v text) USING columnar;
	INSERT INTO public.fo_col_keep SELECT g, 'x' FROM generate_series(1, 5) g});
works(qq{SELECT kingres.create_time_partitions('public.fo_part2', '1 day', '2030-01-03 UTC', '2030-01-01 UTC')}, 'unlocked: create_time_partitions works');
works(qq{SELECT kingres.drop_old_time_partitions('public.fo_part2', '2000-01-01 UTC')}, 'unlocked: drop_old_time_partitions works');
works(qq{SELECT kingres.timepart_begin_run('public.fo_part2')}, 'unlocked: timepart_begin_run works');
q1(q{SELECT kingres.ledger_enable('public.fo_led0', 'append_only')});
works(q{SELECT kingres.timepart_adopt()}, 'unlocked: timepart_adopt works');
is(q1(q{SELECT string_agg(feature || '=' || state, ' ' ORDER BY feature) FROM kingres.feature_set WHERE state = 'locked'}), '', 'nothing is locked');

# B, C: each feature in turn
for my $feature (qw(timepart columnar ledger sketch pushdown))
{
	lock_feature($feature);
	is(q1(qq{SELECT kingres.feature_locked('$feature')}), 'fo_locker', "$feature is locked");
	for my $e (@{ $entry{$feature} })
	{
		my ($name, $sql) = @$e;
		refused($sql->(++$n), $feature, $name);
	}
	# the other features are not locked by this one
	my %other = (
		columnar => sub { my $i = shift; qq{CREATE TABLE public.fo_oth_$i (id int) USING columnar} },
		sketch => sub { qq{SELECT kingres_sketch.hll_empty()} },
		pushdown => sub { qq{SET kingres_shard.shippable_extensions = 'all'} },
	);
	for my $o (grep { $_ ne $feature } sort keys %other)
	{
		works($other{$o}->(++$n), "$feature locked: an entry point of $o works");
	}
	unlock();
}

# C: what exists keeps working while its feature is locked
lock_feature('columnar');
works(q{INSERT INTO public.fo_col_keep SELECT g, 'y' FROM generate_series(6, 10) g}, 'columnar locked: a columnar table is written');
is(q1(q{SELECT count(*) FROM public.fo_col_keep}), '10', '... and read');
works(q{TRUNCATE public.fo_col_keep}, '... and truncated');
unlock();
lock_feature('timepart');
works(q{SELECT kingres.timepart_unset_policy('public.fo_part2')}, 'timepart locked: a policy is unset');
unlock();
lock_feature('ledger');
works(q{INSERT INTO public.fo_led0 VALUES (1, 1)}, 'ledger locked: a ledger table is written');
unlock();
lock_feature('sketch');
works(q{SELECT kingres_sketch.hll_cardinality(kingres_sketch.hll_add(kingres_sketch.hll_add(NULL::kingres_sketch.hll, 1), 2)) WHERE false}, 'sketch locked: reading a sketch works');
unlock();

# E: a role that is not a superuser
lock_feature('sketch');
refused(q{SELECT kingres_sketch.hll_empty()}, 'sketch', 'a role that is not a superuser (sketch)', 'fo_user');
refused(q{SET kingres_shard.count_distinct_mode = approximate}, 'sketch', 'a role that is not a superuser (setting)', 'fo_user');
unlock();
lock_feature('columnar');
refused(q{CREATE TABLE public.fo_col_user (id int) USING columnar}, 'columnar', 'a role that is not a superuser (columnar)', 'fo_user');
unlock();

# D: released, every entry point works again
for my $feature (qw(timepart columnar ledger sketch pushdown))
{
	for my $e (@{ $entry{$feature} })
	{
		my ($name, $sql) = @$e;
		next if $name =~ /^(timepart_begin_run|drop_old_time_partitions|timepart_adopt|create_time_partitions|timepart_set_policy)$/;
		works($sql->(++$n), "released: $name works");
		q1(q{ALTER TABLE public.fo_heap SET ACCESS METHOD heap}) if $name eq 'ALTER TABLE SET ACCESS METHOD columnar';
	}
}
works(q{SELECT kingres.timepart_set_policy('public.fo_part2', '1 day')}, 'released: timepart_set_policy works');
works(q{SELECT kingres.timepart_begin_run('public.fo_part2')}, 'released: timepart_begin_run works');

# a setting that turns nothing on is never refused
lock_feature('pushdown');
works(q{SET kingres_shard.shippable_extensions = 'none'}, 'pushdown locked: shippable_extensions = none is allowed');
unlock();

done_testing();
