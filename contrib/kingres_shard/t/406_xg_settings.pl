# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/406_xg_settings.pl: the settings of the enforce mode (issue 99, ADR 0085; tests T1.9 and T1.11 of the plan): the value is accepted, the bounds are
# superuser settings, a value set for the database survives a restart, and a mixed cluster (warn on one server, enforce on the others) gates only the
# transactions that start on a server with enforce, which xg_modes() shows.  Three nodes, group g on node g + 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xgs', 'enforce');
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE; SET LOCAL kingres_shard.cross_group = on;';

for my $p ('kingres_shard.xg_gate_timeout', 'kingres_shard.xg_idle_timeout')
{
	my ($rc, $out, $err) = run_sql($n1, "SET ROLE app; SET $p = 100;");
	like($err, qr/permission denied to set parameter/, "$p is a superuser setting");
	($rc, $out, $err) = run_sql($n1, "SET $p = 100; SHOW $p;");
	is($rc, 0, "$p can be set by a superuser");
}
my ($rc, $out, $err) = run_sql($n1, "SET kingres_shard.serializable_across_groups = 'bogus';");
like($err, qr/invalid value for parameter "kingres_shard.serializable_across_groups"/, 'an unknown value is refused');
($rc, $out, $err) = run_sql($n1, "SET ROLE app; SET kingres_shard.cross_group = on; SHOW kingres_shard.cross_group;");
is($rc, 0, 'the hint is a user setting');

# a value set for the database survives a restart
$n2->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.xg_gate_timeout = '1234'");
$n2->restart;
is($n2->safe_psql('postgres', 'SHOW kingres_shard.xg_gate_timeout'), '1234ms', 'xg_gate_timeout survives a restart');
is($n2->safe_psql('postgres', 'SHOW kingres_shard.serializable_across_groups'), 'enforce', 'and so does the mode');
$n2->safe_psql('postgres', 'ALTER DATABASE postgres RESET kingres_shard.xg_gate_timeout');

# a mixed cluster: node 2 has warn; a transaction that starts there is not gated, one that starts on node 1 is gated everywhere
$n2->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = 'warn'");
my @e0 = map { $_->safe_psql('postgres', 'SELECT epoch FROM kingres.xg_gate') } @$nodes;
{
	my $s = sess($n2);
	my ($o, $e) = xq($s, "$SER SELECT count(*) FROM public.kv WHERE id IN ($k->{0}[0], $k->{2}[0]); COMMIT;");
	unlike($e, qr/ERROR/, 'a transaction that starts on the warn server runs');
	$s->quit;
	my @e1 = map { $_->safe_psql('postgres', 'SELECT epoch FROM kingres.xg_gate') } @$nodes;
	is(join(',', @e1), join(',', @e0), 'and takes no gate (documented: only transactions that start on a server with enforce are gated)');
	$s = sess($n1);
	($o, $e) = xq($s, "$SER SELECT count(*) FROM public.kv WHERE id IN ($k->{0}[0], $k->{2}[0]); COMMIT;");
	unlike($e, qr/ERROR/, 'one that starts on the enforce server runs');
	$s->quit;
	@e1 = map { $_->safe_psql('postgres', 'SELECT epoch FROM kingres.xg_gate') } @$nodes;
	ok($e1[0] > $e0[0] && $e1[2] > $e0[2], 'and takes the gates of its groups');
}
{
	my @m = split /\n/, $n2->safe_psql('postgres', "SELECT datname || '/' || rolname || '=' || mode FROM kingres.xg_modes() ORDER BY 1");
	is("@m", 'postgres/*=warn', 'xg_modes() on the warn server shows its value');
	is($n1->safe_psql('postgres', 'SELECT count(DISTINCT mode) FROM kingres.xg_modes()'), '1', 'and the enforce server shows its own');
}
done_testing();
