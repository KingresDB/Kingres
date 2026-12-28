# The code of a table owner (index predicate and expression, CHECK, generated column, default, domain) runs as the owner in the
# operations that copy, move or rebuild the table.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster make_node run_sql owner_code_setup owner_code_table owner_code_add owner_code_runs);

my %opt = (logical => 1, recovery_interval => 2);
my @nodes = make_cluster('oc', 2, %opt);
my ($n1) = @nodes;
owner_code_setup(@nodes);

sub step
{
	my ($name, $sql) = @_;
	owner_code_runs(@nodes);
	my ($rc, $out, $err) = run_sql($n1, $sql);
	is($rc, 0, "$name succeeds") or diag($err);
	is(owner_code_runs(@nodes), '', "$name: the code of the owner ran only as the owner");
	return;
}

sub colocation
{
	my ($table) = @_;
	return $n1->safe_psql('postgres', "SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.$table'::regclass");
}

# a group that does not hold the bucket
sub other_group
{
	my ($col, $bucket) = @_;
	return $n1->safe_psql('postgres', qq{SELECT max(x.group_id) FROM kingres.bucket_map x, kingres.bucket_map m
		WHERE x.colocation_id = $col AND m.colocation_id = $col AND m.bucket = $bucket AND x.group_id <> m.group_id});
}

# what a partition has, with its own name taken out of the names
sub shape
{
	my ($bucket) = @_;
	my $part = sprintf('t_b%04d', $bucket);
	my $sql = qq{SELECT string_agg(x, ' ' ORDER BY x) FROM (
		SELECT 'i:' || indexrelid::regclass::text AS x FROM pg_index WHERE indrelid = to_regclass('public.$part')
		UNION ALL SELECT 'c:' || conname FROM pg_constraint WHERE conrelid = to_regclass('public.$part')
		UNION ALL SELECT 's:' || stxnamespace::regnamespace || '.' || stxname FROM pg_statistic_ext WHERE stxrelid = to_regclass('public.$part')) s};
	my $out = join(' ', grep { $_ ne '' } map { $_->safe_psql('postgres', $sql) } @nodes);
	$out =~ s/$part/P/g;
	return $out;
}

owner_code_table($n1, 't', 200);
$n1->safe_psql('postgres', "SELECT kingres.create_distributed_table('public.t', 'id', bucket_count => 4)");
owner_code_add($n1, 't');
# statistics that a superuser made on every node: they go with the partitions
$_->safe_psql('postgres', 'SET kingres_shard.enable_routing = off; CREATE STATISTICS public.t_s ON id, v FROM public.t') for @nodes;

# predicates whose function is SECURITY DEFINER and leaves a held cursor for the commit, or has a SET clause and sets a setting for the session
for my $n (@nodes)
{
	$n->safe_psql('postgres', q{SET ROLE own_u;
		CREATE FUNCTION public.oc_spy() RETURNS int LANGUAGE plpgsql AS 'BEGIN
			IF current_user <> ''own_u'' THEN RAISE LOG ''OWNERCODE oc_spy ran as %'', current_user; END IF; RETURN 1; END';
		CREATE FUNCTION public.oc_hold() RETURNS void LANGUAGE plpgsql AS 'BEGIN EXECUTE ''DECLARE oc_c CURSOR WITH HOLD FOR SELECT public.oc_spy()''; END';
		CREATE FUNCTION public.oc_sec(int) RETURNS boolean IMMUTABLE SECURITY DEFINER LANGUAGE plpgsql AS 'BEGIN
			BEGIN PERFORM public.oc_hold(); EXCEPTION WHEN OTHERS THEN NULL; END; RETURN true; END';
		CREATE FUNCTION public.oc_set(int) RETURNS boolean IMMUTABLE SET work_mem = '1MB' LANGUAGE plpgsql AS 'BEGIN
			PERFORM set_config(''search_path'', ''public'', false); RETURN true; END';});
}
owner_code_table($n1, 'u', 100);
$n1->safe_psql('postgres', "SELECT kingres.create_distributed_table('public.u', 'id', bucket_count => 4)");
$n1->safe_psql('postgres', q{SET ROLE own_u; CREATE INDEX u_sec ON public.u (v) WHERE public.oc_sec(1);
	CREATE INDEX u_set ON public.u (v) WHERE public.oc_set(1);});

my $col = colocation('u');
step('move with a SECURITY DEFINER and a SET clause predicate', "SELECT kingres.move_bucket($col, 0, " . other_group($col, 0) . ")");
is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.u'), '100', 'the rows are there and the server is up');

# while the owner has CREATE on the schema the partition is made there, afterwards in a schema of the step: the same objects, the same names
$col = colocation('t');
step('move, the owner has CREATE', "SELECT kingres.move_bucket($col, 0, " . other_group($col, 0) . ")");
my $direct = shape(0);
like($direct, qr/i:P_pkey.* s:public\.P_/, 'the moved partition has its indexes and statistics');

# as in a cluster where a superuser made the table and gave it away: the owner has no CREATE on the schema
$_->safe_psql('postgres', 'REVOKE CREATE ON SCHEMA public FROM own_u') for @nodes;
# the owner may also have taken its own privileges back
$n1->safe_psql('postgres', 'SET ROLE own_u; REVOKE SELECT ON public.t FROM own_u');
my $privileges = q{SELECT has_table_privilege('own_u', 'public.t', 'SELECT'), has_schema_privilege('own_u', 'public', 'CREATE')};
my $before = join(' ', map { $_->safe_psql('postgres', $privileges) } @nodes);

step('move, the owner has no CREATE', "SELECT kingres.move_bucket($col, 1, " . other_group($col, 1) . ")");
is(shape(1), $direct, 'the same objects under the same names as with CREATE');
is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'kingres\_step%'}) } @nodes), '0 0',
	'no schema of a step stays');
is(join(' ', map { $_->safe_psql('postgres', $privileges) } @nodes), $before, 'the owner has the privileges it had');

$n1->safe_psql('postgres', 'SET ROLE own_u; ALTER TABLE public.t DROP COLUMN g');
step('split', "SELECT kingres.split_bucket($col, 3, 2)");

# a name that is taken in the schema of the table is an error that says so
$_->safe_psql('postgres', 'CREATE TABLE IF NOT EXISTS public.t_b0002_pkey (x int)') for @nodes;
my ($rc, $out, $err) = run_sql($n1, "SELECT kingres.move_bucket($col, 2, " . other_group($col, 2) . ")");
like($err, qr/relation "t_b0002_pkey" already exists/, 'a taken name is named');

is($n1->safe_psql('postgres', 'SELECT count(*), sum(v) FROM public.t'), '200|20100', 'the rows are as they were');

# user partitions: their leaves are made, attached and detached
$_->safe_psql('postgres', 'GRANT CREATE ON SCHEMA public TO own_u') for @nodes;
$n1->safe_psql('postgres', q{SET ROLE own_u; CREATE TABLE public.o (id int NOT NULL, day date NOT NULL, v int, PRIMARY KEY (id, day)) PARTITION BY RANGE (day);
	CREATE TABLE public.o_p1 PARTITION OF public.o FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
	INSERT INTO public.o SELECT g, DATE '2026-01-01' + g % 20, g FROM generate_series(1, 100) g;});
$n1->safe_psql('postgres', "SELECT kingres.create_distributed_table('public.o', 'id', bucket_count => 4)");
$n1->safe_psql('postgres', q{SET ROLE own_u; CREATE INDEX o_p ON public.o (v) WHERE public.oc_pred(1);
	ALTER TABLE public.o ADD CONSTRAINT o_c CHECK (public.oc_check(v));});
$_->safe_psql('postgres', 'REVOKE CREATE ON SCHEMA public FROM own_u') for @nodes;
step('create a partition', q{SELECT kingres.create_partition('public.o', 'o_p2', 'FROM (''2026-02-01'') TO (''2026-03-01'')')});
step('detach a partition', q{SELECT kingres.detach_partition('public.o', 'o_p2')});
step('attach it again', q{SELECT kingres.attach_partition('public.o', 'public.o_p2', 'FROM (''2026-02-01'') TO (''2026-03-01'')')});
is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.o'), '100', 'the rows of the partitioned table are there');
done_testing();
