# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/444_rolling_extension_update.pl
#
# An upgrade to a release with a newer script of kingres_shard replaces the
# libraries of all nodes first and runs ALTER EXTENSION after that, node by node.
# Statements must work in every state in between: all nodes at SQL 0.15 with the
# new library, one node at 0.16, all at 0.16.  Table operations wait for the last.
#
# With KINGRES_PREVIOUS set to an installation of the same major that holds the
# kingres_shard of the previous release (0.15), the tables are made by that
# release, and the state with one node still on its library is run too.  Without
# it the tables are made with the script of 0.15 and the version that the library
# asks for written into pg_extension for that one moment.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_node run_sql keys_of_group);
use AvTest qw(av_configure av_enable);

my $previous = $ENV{KINGRES_PREVIOUS};
undef $previous if defined $previous && $previous eq '';
my @nodes = map {
	make_node("roll$_", logical => 1,
		(defined $previous ? (install_path => $previous) : ()))
} (1 .. 3);
my ($n1, $n2, $n3) = @nodes;

$_->safe_psql('postgres', "CREATE EXTENSION kingres_shard VERSION '0.15'") for @nodes;
$n1->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n1->host, $n1->port));

sub forge_version
{
	my ($version) = @_;
	$_->safe_psql('postgres', "UPDATE pg_extension SET extversion = '$version' WHERE extname = 'kingres_shard'")
	  for @nodes;
}
forge_version('0.16') unless defined $previous;
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $_->host, $_->port)) for ($n2, $n3);
$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val text);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
});
forge_version('0.15') unless defined $previous;
$n1->safe_psql('postgres', 'SELECT kingres.recover_prepared_transactions()');
av_configure(@nodes);

my @k = map { [ keys_of_group($n1, 1, $_, 40) ] } (0 .. 2);
my $used = 0;
my %expected;

# The statements of an application, from every node: a read of all groups, a
# multi-row INSERT, a COPY and an UPDATE that write in all groups, and a read
# under enforced atomic visibility.
sub statements
{
	my ($stage) = @_;
	av_enable('enforce', 'autocommit', @nodes);
	for my $n (@nodes)
	{
		my $who = "$stage, from " . $n->name;
		my @ins = map { $k[$_][$used] } (0 .. 2);
		my @cp = map { $k[$_][ $used + 1 ] } (0 .. 2);
		$used += 2;

		my ($rc, $out, $err) = run_sql($n,
			'INSERT INTO public.kv VALUES ' . join(', ', map { "($_, 'i')" } @ins));
		is($err, '', "$who: multi-row INSERT");
		($rc, $out, $err) = run_sql($n,
			"COPY public.kv FROM stdin;\n" . join('', map { "$_\tc\n" } @cp) . "\\.\n");
		is($err, '', "$who: COPY");
		$expected{$_} = 'i' for @ins;
		$expected{$_} = 'c' for @cp;
		($rc, $out, $err) = run_sql($n, "UPDATE public.kv SET val = val || '.'");
		is($err, '', "$who: UPDATE of every group");
		$expected{$_} .= '.' for keys %expected;
		($rc, $out, $err) = run_sql($n,
			"SELECT count(*), md5(string_agg(id || '=' || val, ',' ORDER BY id)) FROM public.kv");
		is($err, '', "$who: SELECT of every group under atomic visibility");
		my $want = $n1->safe_psql('postgres',
			sprintf("SELECT count(*), md5(string_agg(id || '=' || val, ',' ORDER BY id)) FROM (VALUES %s) v(id, val)",
				join(', ', map { "($_, '$expected{$_}')" } keys %expected)));
		is($out, $want, "$who: the answer is right");
		is($n->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts'), '0', "$who: nothing is left prepared");
	}
}

sub install_of
{
	my ($node, $path) = @_;
	$node->stop;
	$node->{_install_path} = $path;
	$node->start;
}

sub table_operation_refused
{
	my ($stage) = @_;
	my ($rc, $out, $err) = run_sql($n1,
		"CREATE TABLE IF NOT EXISTS public.other (id int PRIMARY KEY); SELECT kingres.create_distributed_table('public.other', 'id')");
	like($err, qr/kingres_shard/, "$stage: a table operation waits for the update of the extension");
}

if (defined $previous)
{
	statements('previous release on every node');
	install_of($_, undef) for ($n1, $n2);
	statements('one node still on the previous library');
	install_of($n3, undef);
}

statements('new library, SQL 0.15 on every node');
table_operation_refused('SQL 0.15 everywhere');

$n2->safe_psql('postgres', 'ALTER EXTENSION kingres_shard UPDATE');
statements('one node at SQL 0.16');
table_operation_refused('one node at 0.16');

if (defined $previous)
{
	# Why the order is all libraries first: the previous library does not
	# work with a node whose script is newer.
	install_of($n3, $previous);
	av_enable('off', 'autocommit', @nodes);
	my ($rc, $out, $err) = run_sql($n3, 'SELECT count(*) FROM public.kv');
	like($err, qr/kingres_shard 0\.16/, 'the previous library refuses a node at SQL 0.16');
	install_of($n3, undef);
}

$_->safe_psql('postgres', 'ALTER EXTENSION kingres_shard UPDATE') for ($n1, $n3);
statements('every node at SQL 0.16');
{
	my ($rc, $out, $err) = run_sql($n1,
		"CREATE TABLE IF NOT EXISTS public.other (id int PRIMARY KEY); SELECT kingres.create_distributed_table('public.other', 'id')");
	is($rc, 0, 'and table operations work again');
}

done_testing();
