# The definition of a table that is distributed is read under a lock: a constraint, an index, a default or a NOT NULL that
# another session has not committed yet is in the new table, and so it is for undistribute and alter. A trigger on a
# partition is refused, extended statistics are named in a warning, and a partition key with a function of a role that
# is not a superuser is refused.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use IPC::Run ();
use KingresShardTest qw(make_cluster run_sql owner_code_setup);

my @nodes = make_cluster('dl', 2, logical => 1, recovery_interval => 2);
my ($n1) = @nodes;
owner_code_setup(@nodes);

# run $call while another session holds $ddl uncommitted; returns (stdout, stderr) of the call
sub with_pending
{
	my ($ddl, $call) = @_;
	my $holder = $n1->background_psql('postgres', on_error_stop => 1);
	$holder->query_safe("BEGIN");
	$holder->query_safe($ddl);
	my ($out, $err) = ('', '');
	my $h = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres', '-c', $call ], '>', \$out, '2>', \$err);
	ok($n1->poll_query_until('postgres', "SELECT EXISTS (SELECT 1 FROM pg_locks WHERE NOT granted)"), "the call waits: $ddl");
	$holder->query_safe("COMMIT");
	$holder->quit;
	$h->finish;
	note($err);
	return ($out, $err);
}

# what each pending statement leaves, asked of the table afterwards
my @cases = (
	[ 'chk', 'ALTER TABLE @T ADD CONSTRAINT late CHECK (v > 0)',
		"SELECT count(*) FROM pg_constraint WHERE conrelid = '\@T'::regclass AND conname = 'late'" ],
	[ 'idx', 'CREATE INDEX late_i ON @T (v)',
		"SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = '\@T'::regclass AND c.relname = 'late_i'" ],
	[ 'def', 'ALTER TABLE @T ALTER COLUMN v SET DEFAULT 7',
		"SELECT count(*) FROM pg_attrdef WHERE adrelid = '\@T'::regclass" ],
	[ 'nn', 'ALTER TABLE @T ALTER COLUMN v SET NOT NULL',
		"SELECT count(*) FROM pg_attribute WHERE attrelid = '\@T'::regclass AND attname = 'v' AND attnotnull" ]);

for my $c (@cases)
{
	my ($tag, $ddl, $check) = @$c;
	my $t = "public.t_$tag";
	s/\@T/$t/g for ($ddl, $check);
	$n1->safe_psql('postgres', "CREATE TABLE $t (id int PRIMARY KEY, v int); INSERT INTO $t SELECT g, g FROM generate_series(1, 40) g");
	my ($out, $err) = with_pending($ddl, "SELECT kingres.create_distributed_table_concurrently('$t', 'id', bucket_count => 2)");
	unlike($err, qr/ERROR/, "$tag: distributed online");
	is($n1->safe_psql('postgres', $check), '1', "$tag: the change is in the new table");
}

# the same for a change of a distributed table
for my $c ([ 'alter', "SELECT kingres.alter_distributed_table('\@T', bucket_count => 3)" ],
	[ 'undist', "SELECT kingres.undistribute_table('\@T')" ])
{
	my ($tag, $call) = @$c;
	my $t = "public.u_$tag";
	$call =~ s/\@T/$t/g;
	$n1->safe_psql('postgres', "CREATE TABLE $t (id int PRIMARY KEY, v int); INSERT INTO $t SELECT g, g FROM generate_series(1, 40) g");
	$n1->safe_psql('postgres', "SELECT kingres.create_distributed_table_concurrently('$t', 'id', bucket_count => 2)");
	my ($out, $err) = with_pending("CREATE INDEX u_${tag}_i ON $t (v)", $call);
	unlike($err, qr/ERROR/, "$tag: done");
	is($n1->safe_psql('postgres', "SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid WHERE i.indrelid = '$t'::regclass AND c.relname = 'u_${tag}_i'"),
		'1', "$tag: the index is in the new table");
}

# a partition key with a function of a role that is not a superuser
$n1->safe_psql('postgres', q{SET ROLE own_u;
	CREATE TABLE public.k (id int NOT NULL, v int) PARTITION BY RANGE ((public.oc_expr(id)));
	CREATE TABLE public.k_1 PARTITION OF public.k FOR VALUES FROM (0) TO (1000);});
my ($rc, $out, $err) = run_sql($n1, "SELECT kingres.create_distributed_table_concurrently('public.k', 'id', bucket_count => 2)");
like($err, qr/oc_expr.*not a superuser/s, 'the partition key is seen by the check of the functions');

# a trigger on a partition
$n1->safe_psql('postgres', q{
	CREATE TABLE public.tr (id int PRIMARY KEY, v int) PARTITION BY RANGE (id);
	CREATE TABLE public.tr_1 PARTITION OF public.tr FOR VALUES FROM (0) TO (1000);
	CREATE FUNCTION public.tr_f() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RETURN NEW; END';
	CREATE TRIGGER leaf_trg BEFORE INSERT ON public.tr_1 FOR EACH ROW EXECUTE FUNCTION public.tr_f();});
($rc, $out, $err) = run_sql($n1, "SELECT kingres.create_distributed_table('public.tr', 'id', bucket_count => 2)");
like($err, qr/trigger "leaf_trg" of its partition/, 'a trigger on a partition is refused');

# extended statistics are named
for my $c ([ 's_block', "SELECT kingres.create_distributed_table('public.s_block', 'id', bucket_count => 2)" ],
	[ 's_online', "SELECT kingres.create_distributed_table_concurrently('public.s_online', 'id', bucket_count => 2)" ])
{
	my ($t, $call) = @$c;
	$n1->safe_psql('postgres', "CREATE TABLE public.$t (id int PRIMARY KEY, a int, b int); CREATE STATISTICS public.${t}_st ON a, b FROM public.$t");
	($rc, $out, $err) = run_sql($n1, $call);
	is($rc, 0, "$t is distributed") or diag($err);
	like($err, qr/WARNING: .*extended statistics "public.${t}_st"/, "$t: the statistics that are not carried are named");
}

# the switch compares the definition of the table with the one the new table was made from. A difference cannot be made by a
# statement (the table is claimed), so the kept value is changed by hand while the operation is held
$n1->safe_psql('postgres', 'CREATE TABLE public.cmp (id int PRIMARY KEY, v int); INSERT INTO public.cmp SELECT g, g FROM generate_series(1, 40) g');
my $gate = "$PostgreSQL::Test::Utils::tmp_check/cmp_$$";
append_to_file($gate, 'x');
my ($cout, $cerr) = ('', '');
my $h = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres',
	'-c', "SET kingres_shard.fault_injection = 'rebuild_after_copy:wait:$gate'",
	'-c', "SELECT kingres.create_distributed_table_concurrently('public.cmp', 'id', bucket_count => 2)" ], '>', \$cout, '2>', \$cerr);
ok(KingresShardTest::wait_for_fault_file("$gate.reached", 60), 'compare: the operation is held after the copy');
$n1->safe_psql('postgres', q{UPDATE kingres.table_operation SET spec = spec || '{"definition": "other"}' WHERE phase = 'copying'});
unlink $gate;
$h->finish;
like($cerr, qr/definition of table "[^"]*cmp" changed/, 'compare: the switch stops');
$n1->safe_psql('postgres', "SELECT kingres.cancel_table_operation(max(op_id)) FROM kingres.table_operation");
is($n1->safe_psql('postgres', "SELECT relkind::text || ' ' || (SELECT count(*) FROM public.cmp) || ' ' || (SELECT count(*) FROM kingres.dist_table WHERE relid = 'public.cmp'::regclass) FROM pg_class WHERE oid = 'public.cmp'::regclass"),
	'r 40 0', 'compare: the table is as before after the cancel');
done_testing();
