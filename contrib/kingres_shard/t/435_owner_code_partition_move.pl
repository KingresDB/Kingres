# Moves of user-partitioned tables (heap and columnar partitions, a default one, a table without a primary key, a table without
# a partition) with writes while they run: the code of the owner (index predicate and expression, CHECK with constant arguments, generated
# column) runs as the owner, and every partition holds the rows of the writes, after a move and after a move that is cancelled.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use IPC::Run ();
use KingresShardTest qw(make_cluster run_sql wait_for_fault_file owner_code_setup owner_code_runs);

my @nodes = make_cluster('pm', 2, logical => 1, recovery_interval => 2,
	extra => "shared_preload_libraries = 'kingres_shard,kingres_columnar'\n");
my ($n1) = @nodes;
$n1->safe_psql('postgres', 'CREATE EXTENSION kingres_columnar');
$nodes[1]->safe_psql('postgres', 'CREATE EXTENSION IF NOT EXISTS kingres_columnar');
owner_code_setup(@nodes);

$n1->safe_psql('postgres', q{SET ROLE own_u;
	CREATE TABLE public.o (id int NOT NULL, day date NOT NULL, v int, PRIMARY KEY (id, day)) PARTITION BY RANGE (day);
	CREATE TABLE public.o_jan PARTITION OF public.o FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
	CREATE TABLE public.o_feb PARTITION OF public.o FOR VALUES FROM ('2026-02-01') TO ('2026-03-01');
	CREATE TABLE public.o_col PARTITION OF public.o FOR VALUES FROM ('2026-03-01') TO ('2026-04-01') USING columnar;
	CREATE TABLE public.o_def PARTITION OF public.o DEFAULT;
	CREATE TABLE public.bare (id int NOT NULL, day date NOT NULL, v int) PARTITION BY RANGE (day);
	CREATE TABLE public.bare_jan PARTITION OF public.bare FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
	CREATE TABLE public.bare_def PARTITION OF public.bare DEFAULT;
	CREATE TABLE public.gen (id int NOT NULL, day date NOT NULL, v int, PRIMARY KEY (id, day)) PARTITION BY RANGE (day);
	CREATE TABLE public.gen_jan PARTITION OF public.gen FOR VALUES FROM ('2026-01-01') TO ('2026-02-01');
	CREATE TABLE public.gen_def PARTITION OF public.gen DEFAULT;
	CREATE TABLE public.none (id int NOT NULL, day date NOT NULL, PRIMARY KEY (id, day)) PARTITION BY RANGE (day);});
my $tables_made = 1;
for my $t ('o', 'bare', 'gen', 'none')
{
	my ($rc, $out, $err) = run_sql($n1, "SELECT kingres.create_distributed_table('public.$t', 'id', bucket_count => 4)");
	is($rc, 0, "$t is distributed") or diag($err);
}
$n1->safe_psql('postgres', q{SET ROLE own_u;
	CREATE INDEX o_p ON public.o (v) WHERE public.oc_pred(1);
	CREATE INDEX o_e ON public.o ((public.oc_expr(1) + public.oc_expr(v)));
	ALTER TABLE public.o ADD CONSTRAINT o_c CHECK (public.oc_check(1));
	ALTER TABLE public.gen ADD COLUMN g int GENERATED ALWAYS AS (public.oc_gen(v)) STORED;
	INSERT INTO public.gen (id, day, v) SELECT x, DATE '2026-01-01' + x % 60, x FROM generate_series(1, 300) x;
	CREATE INDEX bare_p ON public.bare (v) WHERE public.oc_pred(2);
	INSERT INTO public.o (id, day, v) SELECT x, DATE '2026-01-01' + x % 150, x FROM generate_series(1, 600) x;
	INSERT INTO public.bare SELECT x, DATE '2026-01-01' + x % 60, x FROM generate_series(1, 300) x;});

for my $n (@nodes)
{
	my @parts = split /\n/, $n->safe_psql('postgres', q{SELECT oid::regclass FROM pg_class WHERE relname ~ '^bare(_jan|_def)?_b[0-9]+$' ORDER BY oid});
	$n->safe_psql('postgres', "SET kingres_shard.enable_routing = off; ALTER TABLE $_ REPLICA IDENTITY FULL") for @parts;
}
# and objects that a leaf of the bucket has of its own, heap and columnar
for my $leaf ('o_jan', 'o_col')
{
	holder("${leaf}_b0000")->safe_psql('postgres', qq{SET kingres_shard.enable_routing = off; SET ROLE own_u;
		CREATE INDEX ${leaf}_own_p ON public.${leaf}_b0000 (v) WHERE public.oc_pred(3);
		CREATE INDEX ${leaf}_own_e ON public.${leaf}_b0000 ((public.oc_expr(1) + public.oc_expr(v)));
		ALTER TABLE public.${leaf}_b0000 ADD CONSTRAINT ${leaf}_own_c CHECK (public.oc_check(3));});
}
my $col = $n1->safe_psql('postgres', "SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.o'::regclass");
my $keys = $n1->safe_psql('postgres', q{SELECT string_agg(g::text, ',' ORDER BY g) FROM generate_series(1, 6000) g
	WHERE satisfies_hash_partition('public.o'::regclass, 4, 0, g)});
my @keys = split /,/, $keys;
my @leaves = ((map { "o_$_" } qw(jan feb col def)), 'bare_jan', 'bare_def', 'gen_jan', 'gen_def');
sub holder
{
	my ($rel) = @_;
	my ($node) = grep { $_->safe_psql('postgres', "SELECT to_regclass('public.$rel') IS NOT NULL") eq 't' } @nodes;
	return $node;
}
# every leaf of the bucket, with its rows, on the node that has it
sub leaf_rows
{
	my ($node) = @_;
	return join(' ', map {
			"$_=" . as_owner($node, "SELECT count(*) || ':' || coalesce(md5(string_agg(t::text, ',' ORDER BY t::text)), '') FROM public.${_}_b0000 t", 'SET kingres_shard.enable_routing = off; ') } @leaves);
}
my $data = q{SELECT (SELECT md5(string_agg(o::text, ',' ORDER BY id, day)) FROM public.o o), (SELECT md5(string_agg(b::text, ',' ORDER BY id, day, v)) FROM public.bare b),
	(SELECT count(*) FROM public.o), (SELECT count(*) FROM public.bare), (SELECT count(*) FROM public.none),
	(SELECT md5(string_agg(x::text, ',' ORDER BY id, day)) FROM public.gen x)};

# the test reads and writes as the owner: what the log shows is then what the move ran
sub as_owner
{
	my ($node, $sql, $routing) = @_;
	return $node->safe_psql('postgres', ($routing // '') . 'SET ROLE own_u; ' . $sql);
}
my $off = 'SET kingres_shard.enable_routing = off; ';

# writes while a move is held; the rows of the bucket that moves are in every kind of partition
my $run = 0;
sub writes
{
	my ($source) = @_;
	# keys that no run has used yet
	my @k = grep { $_ > 600 } @keys;
	splice(@k, 0, 10 * $run++);
	# the whole tree at once, then rows again in it
	# TRUNCATE of the whole tree on the node that holds the bucket (the statement for all nodes is refused while a move runs)
	as_owner($source, 'TRUNCATE public.bare', $off);
	as_owner($n1, "INSERT INTO public.bare SELECT x, DATE '2026-01-01' + x % 60, x FROM generate_series(1, 100) x");
	as_owner($n1, "UPDATE public.bare SET v = v + 1 WHERE id IN ($keys[0], $keys[1], $keys[2])");
	as_owner($n1, "UPDATE public.bare SET day = day + 45 WHERE id IN ($keys[3], $keys[4])");
	as_owner($n1, "DELETE FROM public.bare WHERE id = $keys[5]");
	# a generated column: updated, moved to the other partition, and new
	as_owner($n1, "UPDATE public.gen SET v = v + 7 WHERE id IN ($keys[0], $keys[1])");
	as_owner($n1, "UPDATE public.gen SET day = day + 40 WHERE id = $keys[2]");
	as_owner($n1, "DELETE FROM public.gen WHERE id = $keys[3]");
	as_owner($n1, "INSERT INTO public.gen (id, day, v) VALUES ($k[7], '2026-01-09', 9), ($k[8], '2026-05-09', 10)");
	# new rows in every partition
	for my $i (0 .. 5)
	{
		my $day = (qw(2026-01-10 2026-02-10 2026-03-10 2026-04-10 2026-04-11 2026-07-10))[$i];
		as_owner($n1, "INSERT INTO public.o (id, day, v) VALUES ($k[$i], '$day', $i)");
	}
	# updates and deletes in the heap partitions (columnar is append only), one that changes the partition
	my @jan = grep { $_ <= 600 && $_ % 150 < 31 } @keys;
	as_owner($n1, "UPDATE public.o SET v = v + 1000 WHERE id IN ($jan[0], $jan[1])");
	as_owner($n1, "UPDATE public.o SET day = '2026-02-15' WHERE id = $jan[2]");
	as_owner($n1, "DELETE FROM public.o WHERE id = $jan[4]");
	# one partition alone, as the node that holds it can
	as_owner($source, 'TRUNCATE public.o_feb_b0000', $off);
	as_owner($n1, "INSERT INTO public.o (id, day, v) VALUES ($k[6], '2026-02-20', 6)");
	return;
}

sub move_held
{
	my ($cancel) = @_;
	my $source = holder('o_jan_b0000');
	my $group = $n1->safe_psql('postgres', qq{SELECT max(n.group_id) FROM kingres.node n, kingres.bucket_map m
		WHERE m.colocation_id = $col AND m.bucket = 0 AND n.group_id <> m.group_id});
	my $file = "$PostgreSQL::Test::Utils::tmp_check/partition_move_$$" . ($cancel ? 'c' : '');
	open(my $fh, '>', $file) or die "$file: $!";
	close($fh);
	my ($out, $err) = ('', '');
	owner_code_runs(@nodes);
	my $move = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres',
		'-c', "SET kingres_shard.fault_injection = 'move_after_subscription:wait:$file'",
		'-c', "SELECT kingres.move_bucket($col, 0, $group)" ], '>', \$out, '2>', \$err);
	ok(wait_for_fault_file("$file.reached", 60), 'the move is held');
	writes($source);
	my $rows = leaf_rows($source);
	my $all = as_owner($n1, $data);
	if ($cancel)
	{
		$n1->safe_psql('postgres', q{SELECT pg_cancel_backend(pid) FROM pg_stat_activity WHERE query LIKE 'SELECT kingres.move_bucket(%' AND pid <> pg_backend_pid()});
	}
	unlink($file);
	$move->finish;
	note("$out$err");
	ok($n1->poll_query_until('postgres', "SELECT NOT EXISTS (SELECT 1 FROM kingres.bucket_move WHERE phase NOT IN ('done', 'failed', 'cancelled', 'aborted', 'cleaning'))"), 'the move ends');
	is(owner_code_runs(@nodes), '', 'the code of the owner ran only as the owner');
	return ($source, $rows, $all, $err);
}

# a move that is cancelled: the source keeps everything
my ($source, $rows, $all, $err) = move_held(1);
like($err, qr/cancel/, 'the move is cancelled');
is(holder('o_jan_b0000')->name, $source->name, 'the bucket stays');
is(leaf_rows($source), $rows, 'every partition holds its rows');
is(as_owner($n1, $data), $all, 'the tables hold the rows');

# and a move that completes
($source, $rows, $all, $err) = move_held(0);
unlike($err, qr/ERROR/, 'the move succeeds');
my $target = holder('o_jan_b0000');
isnt($target->name, $source->name, 'the bucket is on the other node');
is(leaf_rows($target), $rows, 'every partition on the target holds the rows of the source');
is(as_owner($n1, $data), $all, 'the tables hold the rows');
done_testing();
