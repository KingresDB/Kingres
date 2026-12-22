# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/405_xg_anomalies.pl: the anomalies that the mode prevents (issue 99, ADR 0085; tests T1.2, T1.4 and T1.5 of the plan).  Each scenario runs with `warn` first,
# where the anomaly happens (the control), then with `enforce`, where one of the transactions fails with 40001 and the result is serial.
# Three nodes, group g on node g + 1; the sessions are on node 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql keys_of_group);
use XgTest qw(xg_cluster sess xq xqs);

my ($nodes, $k) = xg_cluster('xga', 'enforce');
my ($n1, $n2, $n3) = @$nodes;
my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
my $HINT = 'SET LOCAL kingres_shard.cross_group = on;';
sub setmode { $_->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = '$_[0]'") for @$nodes; }
my ($x, $y) = ($k->{1}[0], $k->{2}[0]);
sub reset_rows { $n1->safe_psql('postgres', "DELETE FROM public.kv WHERE val >= 5000; UPDATE public.kv SET val = 1000;"); }
sub one { my ($s, $sql) = @_; my ($o, $e) = xqs($s, $sql); return ($o, $e); }
my $SERIAL_FAIL = qr/could not serialize access/;

# --- trap 1: a fractured read ----------------------------------------------------------------------------------------------------------
for my $mode ('warn', 'enforce')
{
	setmode($mode); reset_rows();
	my ($q, $p) = (sess($n1), sess($n1));
	my ($o, $e) = one($q, "$SER SELECT val FROM public.kv WHERE id = $x;");
	is("$o|$e", '1000|', "trap 1 ($mode): Q reads group 1");
	($o, $e) = one($p, "$SER $HINT UPDATE public.kv SET val = 2000 WHERE id IN ($x, $y); COMMIT;");
	unlike($e, qr/ERROR/, "trap 1 ($mode): P commits on groups 1 and 2");
	($o, $e) = one($q, "SELECT val FROM public.kv WHERE id = $y;");
	if ($mode eq 'warn') { like($o, qr/^2000$/, "trap 1 (warn, the control): Q reads P's write on group 2 after the old value on group 1 (a fractured read)"); }
	else { like($e, $SERIAL_FAIL, "trap 1 (enforce): Q fails with 40001 at the second group"); }
	xq($q, 'ROLLBACK;'); $q->quit; $p->quit;
}

# --- the long fork ---------------------------------------------------------------------------------------------------------------------
for my $mode ('warn', 'enforce')
{
	setmode($mode); reset_rows();
	my ($r1, $r2, $w) = (sess($n1), sess($n1), sess($n1));
	my @err;
	my ($o, $e) = one($r2, "$SER SELECT val FROM public.kv WHERE id = $x;"); my $r2x = $o; push @err, $e;
	($o, $e) = one($r1, "$SER SELECT val FROM public.kv WHERE id = $y;"); my $r1y = $o; push @err, $e;
	one($w, "UPDATE public.kv SET val = 1 WHERE id = $x;"); one($w, "UPDATE public.kv SET val = 1 WHERE id = $y;");
	($o, $e) = one($r1, "SELECT val FROM public.kv WHERE id = $x;"); my $r1x = $o; push @err, $e;
	($o, $e) = one($r2, "SELECT val FROM public.kv WHERE id = $y;"); my $r2y = $o; push @err, $e;
	my $failed = grep { /$SERIAL_FAIL/ } @err;
	if ($mode eq 'warn') { is("$r1x/$r1y $r2x/$r2y", '1/1000 1000/1', 'long fork (warn, the control): the two readers disagree on the order of the two writes'); }
	else
	{
		cmp_ok($failed, '>=', 1, 'long fork (enforce): at least one reader fails with 40001') or diag("err=@err");
		unlike("$r1x/$r1y $r2x/$r2y", qr{^1/1000 1000/1$}, 'and the fork does not happen');
	}
	xq($_, 'ROLLBACK;') for ($r1, $r2); $_->quit for ($r1, $r2, $w);
}

# a read-only single-group transaction is never gated
{
	setmode('enforce');
	my $s = sess($n1);
	my ($o, $e) = one($s, "$SER SELECT val FROM public.kv WHERE id = $x;");
	is($n2->safe_psql('postgres', q{SELECT count(*) FROM pg_locks WHERE locktype = 'relation' AND relation = 'kingres.xg_gate'::regclass}), '0', 'a single-group read takes no lock on the gate');
	xq($s, 'COMMIT;'); $s->quit;
}

# --- phantoms ----------------------------------------------------------------------------------------------------------------------------
my ($ia, $ib) = ($k->{1}[0] + 100000, 0);
{
	my @a = keys_of_group($n1, 1, 1, 6); my @b = keys_of_group($n1, 1, 2, 6);
	($ia, $ib) = ($a[5], $b[5]);
}
for my $mode ('warn', 'enforce')
{
	setmode($mode); reset_rows();
	my $rule = sub { my ($id) = @_; return "DO \$\$ BEGIN IF (SELECT count(*) FROM public.kv WHERE val >= 5000) = 0 THEN INSERT INTO public.kv VALUES ($id, 5000); END IF; END \$\$;"; };
	my ($a, $b) = (sess($n1), sess($n1));
	my @err;
	my ($o, $e) = one($a, "$SER " . $rule->($ia)); push @err, $e;
	($o, $e) = one($b, "$SER " . $rule->($ib)); push @err, $e;
	($o, $e) = one($a, 'COMMIT;'); push @err, $e;
	($o, $e) = one($b, 'COMMIT;'); push @err, $e;
	my $rows = $n1->safe_psql('postgres', 'SELECT count(*) FROM public.kv WHERE val >= 5000');
	if ($mode eq 'warn') { is($rows, '2', 'phantoms (warn, the control): both inserted, the rule "at most one row" is broken'); }
	else { is($rows, '1', 'phantoms (enforce): the rule holds, one row') or diag("err=@err"); cmp_ok(scalar(grep { /$SERIAL_FAIL/ } @err), '>=', 1, 'phantoms (enforce): the other one failed with 40001'); }
	xq($_, 'ROLLBACK;') for ($a, $b); $_->quit for ($a, $b);
}

done_testing();
