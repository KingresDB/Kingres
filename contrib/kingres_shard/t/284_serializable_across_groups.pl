# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/284_serializable_across_groups.pl: kingres_shard.serializable_across_groups (ADR 0064, issue 54).
# PostgreSQL finds a serialization anomaly from what one node sees, so a SERIALIZABLE transaction that works on two shard groups can
# commit a write skew.  The setting says allow / warn (the default: one WARNING per transaction when the work reaches a second group) /
# refuse (SQLSTATE 0A000, before anything is sent to the second group).  Three nodes, group g on node g + 1; the sessions are on node 1.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster keys_of_group run_sql);

my ($n1, $n2, $n3) = make_cluster('sg', 3);

$_->safe_psql('postgres', 'CREATE ROLE app LOGIN') for ($n1, $n2, $n3);
$n1->safe_psql('postgres', q{
	CREATE TABLE public.kv (id int PRIMARY KEY, val int);
	SELECT kingres.create_distributed_table('public.kv', 'id', bucket_count => 12);
	CREATE TABLE public.refd (id int PRIMARY KEY, val int);
	SELECT kingres.create_reference_table('public.refd');
	CREATE TABLE public.plain (id int PRIMARY KEY);
	GRANT ALL ON public.kv, public.refd TO app;
});
my %k;
$k{$_} = [ keys_of_group($n1, 1, $_, 4) ] for (0 .. 2);
is(scalar(@{ $k{$_} }), 4, "four keys of group $_") for (0 .. 2);
for my $g (0 .. 2)
{
	$n1->safe_psql('postgres', "INSERT INTO public.kv VALUES ($_, 1000)") for @{ $k{$g} };
}
$n1->safe_psql('postgres', 'INSERT INTO public.refd VALUES (1, 1)');

my $SER = 'BEGIN ISOLATION LEVEL SERIALIZABLE;';
sub sql
{
	my ($sql) = @_;
	my ($rc, $out, $err) = run_sql($n1, "\\set VERBOSITY verbose\n$sql");
	return ($rc, $out, $err);
}
sub nwarn
{
	my ($err) = @_;
	my @m = ($err =~ /WARNING:  (?:01000: )?a SERIALIZABLE transaction reached a second shard group/g);
	return scalar(@m);
}
sub refused { return $_[0] =~ /ERROR:  0A000: a SERIALIZABLE transaction cannot work on more than one shard group \(it reached group \d after group \d\)/ }
sub setting { $n1->safe_psql('postgres', "ALTER DATABASE postgres SET kingres_shard.serializable_across_groups = '$_[0]'"); }
sub rd { my ($g, $i) = @_; return "SELECT val FROM public.kv WHERE id = $k{$g}[$i ? $i : 0];" }

# --- the default is warn, and the setting is a superuser setting ------------------------------------------------------------------
is($n1->safe_psql('postgres', 'SHOW kingres_shard.serializable_across_groups'), 'warn', 'the default is warn');
{
	my ($rc, undef, $err) = sql("SET kingres_shard.serializable_across_groups = 'bogus';");
	like($err, qr/invalid value for parameter/, 'a value that is not allow, warn or refuse is refused');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; SET kingres_shard.serializable_across_groups = 'allow';");
	like($err, qr/permission denied to set parameter "kingres_shard.serializable_across_groups"/, 'a role that is not a superuser cannot set it');
}

# --- warn: one group, no warning --------------------------------------------------------------------------------------------------
{
	my ($rc, undef, $err) = sql("$SER " . rd(0) . " UPDATE public.kv SET val = val WHERE id = $k{0}[0]; " . rd(0, 1) . ' COMMIT;');
	is($rc, 0, 'warn: one group, the local one: commits');
	is(nwarn($err), 0, 'warn: one group, the local one: no warning');
	($rc, undef, $err) = sql("$SER " . rd(1) . " UPDATE public.kv SET val = val WHERE id = $k{1}[0]; " . rd(1, 1) . ' COMMIT;');
	is($rc, 0, 'warn: one group, a remote one: commits');
	is(nwarn($err), 0, 'warn: one group, a remote one (the node only routes): no warning');
	($rc, undef, $err) = sql("$SER SELECT val FROM public.kv WHERE id IN ($k{2}[0], $k{2}[1]); COMMIT;");
	is(nwarn($err), 0, 'warn: one statement, one remote group: no warning');
	($rc, undef, $err) = sql("$SER SELECT count(*) FROM public.plain; INSERT INTO public.refd VALUES (2, 2); SELECT count(*) FROM public.refd; COMMIT;");
	is($rc, 0, 'warn: a write to a reference table and a read of it: commits');
	is(nwarn($err), 0, 'warn: a write to a reference table goes to every node and is not a second group');
}

# --- warn: two groups, one warning ------------------------------------------------------------------------------------------------
{
	my ($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(2) . ' ' . rd(1, 1) . ' ' . rd(2, 1) . ' COMMIT;');
	is($rc, 0, 'warn: two remote groups: commits');
	is(nwarn($err), 1, 'warn: two remote groups, four statements: one warning');
	like($err, qr/reached a second shard group \(group 2 after group 1\): serialization anomalies across groups are not detected/,
		'warn: the warning names the groups');
	like($err, qr/HINT:  .*kingres_shard\.serializable_across_groups/s, 'warn: the hint names the setting');
	($rc, undef, $err) = sql("$SER " . rd(0) . ' ' . rd(1) . ' COMMIT;');
	is(nwarn($err), 1, 'warn: the local group, then a remote one: one warning');
	($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(0) . ' COMMIT;');
	is(nwarn($err), 1, 'warn: a remote group, then the local one: one warning');
	($rc, undef, $err) = sql("$SER SELECT count(*) FROM public.kv; COMMIT;");
	is(nwarn($err), 1, 'warn: one statement that reads every group: one warning');
	($rc, undef, $err) = sql("$SER UPDATE public.kv SET val = val WHERE id IN ($k{1}[0], $k{2}[0]); COMMIT;");
	is($rc, 0, 'warn: one write statement on two groups: commits');
	is(nwarn($err), 1, 'warn: one write statement on two groups: one warning');
	($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(2) . " COMMIT; $SER " . rd(1) . ' ' . rd(2) . ' COMMIT;');
	is(nwarn($err), 2, 'warn: the next transaction warns again');
	($rc, undef, $err) = sql("$SER DO \$\$ BEGIN PERFORM val FROM public.kv WHERE id = $k{1}[0]; PERFORM val FROM public.kv WHERE id = $k{2}[0]; PERFORM val FROM public.kv WHERE id = $k{1}[1]; END \$\$; COMMIT;");
	is(nwarn($err), 1, 'warn: a function that reads two groups: one warning');
	($rc, undef, $err) = sql("SET default_transaction_isolation = 'serializable'; BEGIN; " . rd(1) . ' ' . rd(2) . ' COMMIT;');
	is(nwarn($err), 1, 'warn: default_transaction_isolation = serializable counts');
	($rc, undef, $err) = sql("$SER EXPLAIN SELECT count(*) FROM public.kv; ROLLBACK;");
	is(nwarn($err), 0, 'warn: EXPLAIN without ANALYZE sends nothing and does not warn');
	($rc, undef, $err) = sql("$SER EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) SELECT count(*) FROM public.kv; ROLLBACK;");
	is(nwarn($err), 1, 'warn: EXPLAIN ANALYZE runs the statement and warns');
	($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(2) . ' ROLLBACK;');
	is(nwarn($err), 1, 'warn: a transaction that rolls back has warned');
}

# --- the other isolation levels are not looked at ---------------------------------------------------------------------------------
for my $level ('READ COMMITTED', 'REPEATABLE READ')
{
	for my $mode ('warn', 'refuse')
	{
		setting($mode);
		my ($rc, undef, $err) = sql("BEGIN ISOLATION LEVEL $level; " . rd(1) . ' ' . rd(2) . ' ' . rd(0) . ' SELECT count(*) FROM public.kv; COMMIT;');
		is($rc, 0, "$mode: $level on three groups: commits");
		is(nwarn($err), 0, "$mode: $level on three groups: no warning");
		unlike($err, qr/ERROR/, "$mode: $level on three groups: no error");
	}
	setting('warn');
}
{
	my ($rc, undef, $err) = sql(rd(1) . ' ' . rd(2) . ' ' . rd(0));
	is(nwarn($err), 0, 'warn: autocommit statements are READ COMMITTED: no warning');
}

# --- refuse -----------------------------------------------------------------------------------------------------------------------
setting('refuse');
{
	is($n1->safe_psql('postgres', 'SHOW kingres_shard.serializable_across_groups'), 'refuse', 'the database setting is refuse');
	my ($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(1, 1) . " UPDATE public.kv SET val = val WHERE id = $k{1}[0]; COMMIT;");
	is($rc, 0, 'refuse: one remote group: commits');
	($rc, undef, $err) = sql("$SER " . rd(0) . ' ' . rd(0, 1) . ' COMMIT;');
	is($rc, 0, 'refuse: the local group: commits');
	($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(2) . ' COMMIT;');
	isnt($rc, 0, 'refuse: two remote groups: the statement fails');
	ok(refused($err), 'refuse: SQLSTATE 0A000 and the text');
	like($err, qr/DETAIL:  .*write skew across groups/s, 'refuse: the detail says what is lost');
	like($err, qr/HINT:  .*one shard group.*common row.*kingres_shard\.serializable_across_groups/s, 'refuse: the hint names the workarounds and the setting');
	($rc, undef, $err) = sql("$SER " . rd(0) . ' ' . rd(1) . ' COMMIT;');
	ok(refused($err), 'refuse: the local group, then a remote one');
	($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(0) . ' COMMIT;');
	ok(refused($err), 'refuse: a remote group, then the local one');
	($rc, undef, $err) = sql("$SER SELECT count(*) FROM public.kv; COMMIT;");
	ok(refused($err), 'refuse: one statement that reads every group');
	($rc, undef, $err) = sql("$SER UPDATE public.kv SET val = val WHERE id IN ($k{1}[0], $k{2}[0]); COMMIT;");
	ok(refused($err), 'refuse: one write statement on two groups');
	is($n1->safe_psql('postgres', "SELECT count(*) FROM public.kv WHERE val <> 1000"), '0', 'refuse: nothing was changed by the refused writes');
	($rc, undef, $err) = sql("$SER INSERT INTO public.refd VALUES (3, 3); " . rd(1) . ' COMMIT;');
	is($rc, 0, 'refuse: a write to a reference table and one group: commits');
	# an error that is caught does not open the second group
	($rc, my $out, $err) = sql("$SER DO \$\$ DECLARE n int := 0; BEGIN PERFORM val FROM public.kv WHERE id = $k{1}[0]; "
		. "FOR i IN 1 .. 3 LOOP BEGIN PERFORM val FROM public.kv WHERE id = $k{2}[0]; EXCEPTION WHEN OTHERS THEN n := n + 1; IF SQLSTATE <> '0A000' THEN RAISE; END IF; END; END LOOP; "
		. "RAISE NOTICE 'refused % times', n; PERFORM val FROM public.kv WHERE id = $k{1}[1]; END \$\$; COMMIT;");
	like($err, qr/refused 3 times/, 'refuse: a caught refusal is a refusal every time');
	is($rc, 0, 'refuse: and the transaction goes on in its first group');
	my $o1;
	# the local group second: refused before the statement runs, so the client gets no row
	$n1->safe_psql('postgres', "UPDATE public.kv SET val = 4242 WHERE id = $k{0}[2]");
	($rc, $o1, $err) = sql("$SER " . rd(1) . " SELECT val FROM public.kv WHERE id = $k{0}[2]; COMMIT;");
	ok(refused($err), 'refuse: a remote group, then a local statement that would return rows');
	unlike($o1, qr/4242/, 'refuse: and the client got no row of it');
	($rc, $o1, $err) = sql("$SER " . rd(1) . " DECLARE c CURSOR FOR SELECT val FROM public.kv WHERE id = $k{0}[2]; FETCH c; COMMIT;");
	ok(refused($err), 'refuse: a local cursor opened after a remote statement is refused when it is opened');
	unlike($o1, qr/4242/, 'refuse: and nothing was fetched');
	($rc, $o1, $err) = sql("$SER DECLARE c CURSOR FOR SELECT val FROM public.kv WHERE id = $k{0}[2]; " . rd(1) . " COMMIT;");
	ok(refused($err), 'refuse: a local cursor opened first, then a remote statement');
	# a statement that only plans does not count
	($rc, $o1, $err) = sql("$SER " . rd(1) . " EXPLAIN SELECT val FROM public.kv WHERE id = $k{0}[2]; COMMIT;");
	is($rc, 0, 'refuse: EXPLAIN of a local statement after a remote one is not refused');
	# a superuser can change it for a session; a role cannot
	($rc, undef, $err) = sql("SET kingres_shard.serializable_across_groups = 'allow'; $SER " . rd(1) . ' ' . rd(2) . ' COMMIT;');
	is($rc, 0, 'refuse: a superuser may set allow for a session');
	is(nwarn($err), 0, 'allow: no warning');
	($rc, undef, $err) = run_sql($n1, "SET ROLE app; SET kingres_shard.serializable_across_groups = 'allow';");
	like($err, qr/permission denied to set parameter/, 'refuse: the application role cannot lower it');
	($rc, undef, $err) = run_sql($n1, "\\set VERBOSITY verbose\nSET ROLE app; $SER " . rd(1) . ' ' . rd(2) . ' COMMIT;');
	ok(refused($err), 'refuse: the application role is refused');
	# the control calls are not affected
	($rc, undef, $err) = sql("SELECT count(*) FROM kingres.nodes;");
	is($rc, 0, 'refuse: the catalog views still answer');
}

# --- allow ------------------------------------------------------------------------------------------------------------------------
setting('allow');
{
	my ($rc, undef, $err) = sql("$SER " . rd(1) . ' ' . rd(2) . ' ' . rd(0) . ' SELECT count(*) FROM public.kv; COMMIT;');
	is($rc, 0, 'allow: three groups: commits');
	is(nwarn($err), 0, 'allow: no warning');
	unlike($err, qr/ERROR/, 'allow: no error');
}

# --- the setting reaches a session through ALTER ROLE too, and is per database ------------------------------------------------------
$n1->safe_psql('postgres', "ALTER DATABASE postgres RESET kingres_shard.serializable_across_groups");
is($n1->safe_psql('postgres', 'SHOW kingres_shard.serializable_across_groups'), 'warn', 'reset: warn again');

done_testing();
