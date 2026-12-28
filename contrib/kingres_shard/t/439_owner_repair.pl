# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/439_owner_repair.pl: the block of the update to 0.15 that gives bucket partitions to the owner of their table (issue 124), on tables as an older release left them,
# one of them with an online distribution that has not finished, and its refusal when the lock table is too small for one transaction.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql wait_for_fault_file);

my @nodes = make_cluster('rep', 2, logical => 1, recovery_interval => 2);
my ($n1, $n2) = @nodes;

chomp(my $share = `pg_config --sharedir`);
my ($repair) = slurp_file("$share/extension/kingres_shard--0.14--0.15.sql") =~ /(DO \$kgown\$.*?\$kgown\$;)/s;
ok($repair, 'the block is in the update script');

$_->safe_psql('postgres', 'CREATE ROLE own_u LOGIN; GRANT CREATE ON SCHEMA public TO own_u') for @nodes;

# partitions, of bucket tables or of the new table of an operation, that the owner of the parent does not own
sub wrong
{
	return join(',', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_class p ON p.oid = i.inhparent
		WHERE c.relkind IN ('r', 'p') AND p.relkind = 'p' AND c.relowner <> p.relowner}) } @nodes);
}

# what an older release left: the partitions belong to the superuser
sub as_before
{
	my ($like) = @_;
	for my $n (@nodes)
	{
		$n->safe_psql('postgres', qq{SET kingres_shard.enable_routing = off;
			SELECT format('ALTER TABLE %s OWNER TO %I', i.inhrelid::regclass, pg_get_userbyid(10))
			  FROM pg_inherits i JOIN pg_class p ON p.oid = i.inhparent WHERE p.relname ~ '$like' AND p.relkind = 'p' \\gexec});
	}
}

$n1->safe_psql('postgres', q{
	CREATE TABLE public.a (id int PRIMARY KEY, b text);
	ALTER TABLE public.a OWNER TO own_u;
	INSERT INTO public.a SELECT x, x::text FROM generate_series(1, 200) x;
	SELECT kingres.create_distributed_table('public.a', 'id', bucket_count => 64);
	CREATE INDEX a_b ON public.a (b);
	CREATE TABLE public.c (id int PRIMARY KEY, b text);
	ALTER TABLE public.c OWNER TO own_u;
	INSERT INTO public.c SELECT x, x::text FROM generate_series(1, 200) x;
});

# an online distribution that is held after its new table was made
my $gate = "$PostgreSQL::Test::Utils::tmp_check/gate_repair_$$";
append_to_file($gate, 'x');
my ($hout, $herr) = ('', '');
my $h = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres',
	'-c', "SET kingres_shard.fault_injection = 'rebuild_after_shadow:wait:$gate'",
	'-c', "SELECT kingres.create_distributed_table_concurrently('public.c', 'id', bucket_count => 4)" ],
	'>', \$hout, '2>', \$herr);
ok(wait_for_fault_file("$gate.reached", 60), 'an online distribution is held');

as_before('^a$|^kingres_shadow_[0-9]+$');
isnt(wrong(), '0,0', 'the partitions are the superuser\'s');

for my $round (1, 2)
{
	for my $n (@nodes)
	{
		my ($rc, $out, $err) = run_sql($n, "SET kingres_shard.enable_routing = off;\n$repair");
		is($rc, 0, "the block, round $round, on " . $n->name) or diag($err);
	}
	is(wrong(), '0,0', "every partition is the owner's after round $round");
}

unlink $gate;
unlink "$gate.reached";
$h->finish;
is($herr, '', 'the online distribution ends');
is($n1->safe_psql('postgres', 'SET ROLE own_u; SELECT count(*) FROM public.c'), '200', 'with its rows');
is(wrong(), '0,0', 'and its partitions are the owner\'s');

# a lock table that is too small: nothing is changed, and the message says which setting and which value
as_before('^a$');
my $before = wrong();
$n1->append_conf('postgresql.conf', "max_locks_per_transaction = 10\nmax_connections = 20\nmax_prepared_transactions = 5\n");
$n1->restart;
my ($rc, $out, $err) = run_sql($n1, "SET kingres_shard.enable_routing = off;\n$repair");
isnt($rc, 0, 'refused with a small lock table');
like($err, qr/max_locks_per_transaction is 10, it must be at least (\d+)/, 'with the setting and a value that is enough');
my ($need) = $err =~ /at least (\d+)/;
is(wrong(), $before, 'nothing was changed');
$n1->append_conf('postgresql.conf', "max_locks_per_transaction = " . ($need // 64) . "\n");
$n1->restart;
($rc, $out, $err) = run_sql($n1, "SET kingres_shard.enable_routing = off;\n$repair");
is($rc, 0, 'the value that the message names is enough') or diag($err);
($rc, $out, $err) = run_sql($n2, "SET kingres_shard.enable_routing = off;\n$repair");
is($rc, 0, 'the block on the other node') or diag($err);
is(wrong(), '0,0', 'every partition is the owner\'s');

done_testing();
