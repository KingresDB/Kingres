# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# Helpers of the tests of kingres_shard.serializable_across_groups = enforce (issue 99, tests 400 and up): a three node cluster with
# the setting on, a table with four keys on each group, and sessions that stay open between steps.

package XgTest;

use strict;
use warnings FATAL => 'all';
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group run_sql);
use Exporter 'import';

our @EXPORT_OK = qw(xg_cluster sess xq xqs);

# Three nodes, group g on node g + 1; the setting is $mode on every node; the table public.kv has four keys per group (value 1000).
sub xg_cluster
{
	my ($prefix, $mode, %opt) = @_;
	my @n = make_cluster($prefix, 3, %opt);
	$_->safe_psql('postgres', 'CREATE ROLE app LOGIN') for @n;
	$_->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = '$mode'") for @n;
	$n[0]->safe_psql('postgres', q{
		CREATE TABLE public.kv (id int PRIMARY KEY, val int);
		SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
		GRANT ALL ON public.kv TO app;
	});
	my %k;
	$k{$_} = [ keys_of_group($n[0], 1, $_, 4) ] for (0 .. 2);
	for my $g (0 .. 2)
	{
		$n[0]->safe_psql('postgres', "INSERT INTO public.kv VALUES ($_, 1000)") for @{ $k{$g} };
	}
	return (\@n, \%k);
}

# A session that stays open; errors do not end it.
sub sess
{
	my ($node, %o) = @_;
	return $node->background_psql('postgres', on_error_stop => 0, %o);
}

# One statement (or several) on a session: (output, error text).
sub xq
{
	my ($s, $sql) = @_;
	$s->{stderr} = '';
	my $out = $s->query($sql);
	my $err = $s->{stderr};
	$s->{stderr} = '';
	return ($out, $err);
}

# The same, one line of output with the white space cut.
sub xqs
{
	my ($out, $err) = xq(@_);
	$out =~ s/^\s+|\s+$//g;
	return ($out, $err);
}

1;
