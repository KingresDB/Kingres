# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/350_bundled_extensions.pl: the matrix of the extension design (design/extension-management-phase15.md, "Test matrix") run on the three bundled
# third-party extensions, pgvector (vector), pg_cron and pgaudit: what the registry says, the libraries that must be loaded first and the order of the
# restarts, install, the version rules, drop and its dependents, add_node with and without the extension, a distributed table with a vector column and its
# indexes (the complete scan must answer as a local table does, and a bucket move keeps the answers), the pg_cron job and where it runs, the audit lines of
# pgaudit on every node, and the promoted standby of the map group.
#
# The files of the extensions come from kingres/packaging/extensions/build-extension.sh, installed into the installation that runs the test (the staged
# tree has the same layout).  The test skips itself when they are not there.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql make_node make_cluster release_node make_standby wait_catchup promote_standby);
use KingresExtTest qw(err_of ext_at reg_row);

my $AT = chr(64);

# Is the installation one that has the bundled files?
{
	my $probe = make_node('bx_probe');
	my $have = $probe->safe_psql('postgres', q{SELECT count(*) FROM pg_available_extensions WHERE name IN ('vector', 'pg_cron', 'pgaudit')});
	release_node($probe);
	plan skip_all => 'the bundled extensions (vector, pg_cron, pgaudit) are not installed in this installation' if $have != 3;
}

my $LIBS = "shared_preload_libraries = 'kingres_shard,pgaudit,pg_cron'\n"
  . "cron.use_background_workers = on\ncron.database_name = 'postgres'\nmax_worker_processes = 48\n"
  . "pgaudit.log = 'write, ddl'\npgaudit.log_relation = on\nlog_line_prefix = '%m [%p] %a '\n";

sub everywhere
{
	my ($nodes, $name) = @_;
	return join(' ', map { ext_at($_, $name) || '-' } @$nodes);
}

sub problems
{
	my ($n) = @_;
	return $n->safe_psql('postgres', q{SELECT coalesce(string_agg(check_name || ':' || node_id, ' ' ORDER BY check_name, node_id), '') FROM kingres.check_cluster()});
}

sub prepared
{
	return join('', map { $_->safe_psql('postgres', 'SELECT count(*) FROM pg_prepared_xacts') } @_);
}

sub with_libs
{
	my ($node) = @_;
	$node->append_conf('postgresql.conf', $LIBS);
	$node->restart;
}

sub run_one
{
	my ($node, $sql, $db) = @_;
	my ($out, $err);
	my $rc = $node->psql($db // 'postgres', $sql, stdout => \$out, stderr => \$err);
	return ($rc, $out, $err);
}

# ============================================================================================================
# 1. A cluster whose nodes have the files and not the libraries: the registry, KE-free refusals of the server, and the restarts
# ============================================================================================================
my @nodes = make_cluster('bx', 3, logical => 1);
my ($n1, $n2, $n3) = @nodes;

my %row = map { my @f = split /\|/; ($f[0] => \@f) } split /\n/, $n1->safe_psql('postgres',
	q{SELECT name || '|' || status || '|' || placement || '|' || versions || '|' || tested_version FROM kingres.supported_extensions WHERE name IN ('vector', 'pg_cron', 'pgaudit')});
is(join(',', sort keys %row), 'pg_cron,pgaudit,vector', 'the registry lists the three bundled extensions');
is($row{vector}[1] . '/' . $row{vector}[2] . '/' . $row{vector}[3], 'supported/everywhere/0.8.7', 'vector: supported, every node, one version');
is($row{pg_cron}[2] . '/' . $row{pg_cron}[3], 'mapGroup/1.5, 1.6', 'pg_cron: the map group primary only, SQL versions 1.5 and 1.6');
like($row{pgaudit}[2] . '/' . $row{pgaudit}[3], qr/^perNode\/(18\.1|19\.0)$/, 'pgaudit: every node, each its own, the release of this major');
my $major = $n1->safe_psql('postgres', q{SELECT current_setting('server_version_num')::int / 10000});
is($row{pgaudit}[3], $major == 18 ? '18.1' : '19.0', '... which is the one of the major that runs');

# The libraries are not loaded yet: the server refuses, on the node that is asked, and nothing is made anywhere.
for my $ext (qw(pg_cron pgaudit))
{
	my $err = err_of($n1, "SELECT kingres.switch_extension_on('$ext')");
	like($err, qr/ERROR:  KE004: extension "$ext" needs the library "$ext" in shared_preload_libraries, and this server has not loaded it/, "$ext without its library is refused with KE004 on the node that is asked");
	is(everywhere(\@nodes, $ext), '- - -', '... and no node has it');
	is(join('', map { reg_row($_, $ext) } @nodes), '', '... nor a row');
}
is(prepared(@nodes), '000', 'no prepared transaction is left behind');

# The restarts: the map group primary (node 1) first is the wrong order for an install, but it shows that a node without the library fails the whole
# statement and changes nothing.
with_libs($n1);
my $err = err_of($n1, q{SELECT kingres.switch_extension_on('pgaudit')});
like($err, qr/ERROR:  KE004: extension "pgaudit" needs the library "pgaudit" in shared_preload_libraries, and node 2 has not loaded it/, "the library is loaded here and not on node 2 or 3: KE004 names the node that lacks it");
is(everywhere(\@nodes, 'pgaudit'), '- - -', '... nothing is created on any node, the node that has the library included');
is(prepared(@nodes), '000', '... and nothing is prepared');
with_libs($_) for ($n3, $n2);    # the order of the control plane for an added library: standbys, other primaries, the map group last (here: already done)
is(prepared(@nodes), '000', 'the three nodes run with the libraries');
is($n3->safe_psql('postgres', q{SHOW shared_preload_libraries}), 'kingres_shard,pgaudit,pg_cron', 'the list is the fixed head and the libraries by their rank');

# ============================================================================================================
# 2. pgvector
# ============================================================================================================
my $res = $n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('vector')});
like($res, qr/"state": "managed".*"version": "0\.8\.7"|"version": "0\.8\.7".*"state": "managed"/s, 'switch_extension_on(vector) answers with the row');
is(everywhere(\@nodes, 'vector'), join(' ', ("0.8.7${AT}public") x 3), 'vector is on every node, at the registry version, in public');
is(join(' ', map { reg_row($_, 'vector') } @nodes), join(' ', ('0.8.7:managed') x 3), 'every node has its row');
is($n3->safe_psql('postgres', q{SELECT '[1,2,3]'::vector <-> '[1,2,4]'::vector}), '1', 'the type and the operator work on another node');
$err = err_of($n1, q{ALTER EXTENSION vector UPDATE TO '0.8.6'});
like($err, qr/ERROR:  KE001: version "0\.8\.6" of extension "vector" is not in the registry/, 'an update to a version that is not bundled is KE001');
$err = err_of($n1, q{SELECT kingres.update_extension('vector', '0.8.6')});
like($err, qr/ERROR:  KE001/, '... the same from the function');
like($n1->safe_psql('postgres', q{SELECT kingres.update_extension('vector', '0.8.7')}), qr/"version": "0\.8\.7"/, 'an update to the bundled version is a no-op');
$err = err_of($n1, q{CREATE EXTENSION IF NOT EXISTS vector VERSION '0.8.6'});
is(everywhere(\@nodes, 'vector'), join(' ', ("0.8.7${AT}public") x 3), 'the version on the nodes did not change');

# a local table with an index
$n1->safe_psql('postgres', q{
	CREATE TABLE public.loc (id int PRIMARY KEY, embedding vector(3));
	INSERT INTO public.loc SELECT i, ('[' || (i % 7) || ',' || (i % 11) || ',' || (i % 13) || ']')::vector FROM generate_series(1, 300) i;
	CREATE INDEX loc_hnsw ON public.loc USING hnsw (embedding vector_l2_ops);
	CREATE INDEX loc_ivf ON public.loc USING ivfflat (embedding vector_cosine_ops) WITH (lists = 3);
	CREATE TABLE public.loc_plain AS SELECT * FROM public.loc;
});
is($n1->safe_psql('postgres', q{SET enable_seqscan = off; SELECT count(*) FROM (SELECT id FROM public.loc ORDER BY embedding <-> '[3,4,5]' LIMIT 5) s}), '5', 'a local table uses its HNSW index');
like($n1->safe_psql('postgres', q{SET enable_seqscan = off; EXPLAIN (COSTS OFF) SELECT id FROM public.loc ORDER BY embedding <-> '[3,4,5]' LIMIT 5}), qr/Index Scan using loc_hnsw/, '... in the plan');

# a distributed table
$n1->safe_psql('postgres', q{
	CREATE TABLE public.items (id int PRIMARY KEY, embedding vector(3), tag text);
	SELECT kingres.create_distributed_table('public.items', 'id', bucket_count => 6);
});
$n1->safe_psql('postgres', q{INSERT INTO public.items SELECT i, ('[' || (i % 7) || ',' || (i % 11) || ',' || (i % 13) || ']')::vector, 't' || i FROM generate_series(1, 300) i});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.items}), '300', 'a distributed table with a vector column takes 300 rows');
is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_class WHERE relname ~ '^items_b[0-9]+$' AND relkind = 'r'}) } @nodes), '2 2 2', 'two buckets on each group');
$n1->safe_psql('postgres', q{CREATE INDEX items_hnsw ON public.items USING hnsw (embedding vector_l2_ops)});
$n1->safe_psql('postgres', q{CREATE INDEX items_ivf ON public.items USING ivfflat (embedding vector_cosine_ops) WITH (lists = 3)});
my $idx_per_node = join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam WHERE am.amname IN ('hnsw', 'ivfflat') AND i.indrelid::regclass::text ~ '^(public\.)?items_b'}) } @nodes);
is($idx_per_node, '4 4 4', 'both indexes were made on the two leaves of every group (2 indexes x 2 leaves)');

# the complete scan answers as the local table does
sub ordered
{
	my ($node, $table, $op, $q, $lim) = @_;
	return $node->safe_psql('postgres', "SELECT string_agg(id::text, ',' ORDER BY d, id) FROM (SELECT id, embedding $op '$q' AS d FROM public.$table ORDER BY embedding $op '$q', id LIMIT $lim) s");
}
for my $spec (['<->', '[3,4,5]', 10], ['<=>', '[1,2,3]', 10], ['<#>', '[6,6,6]', 7], ['<+>', '[0,0,0]', 12])
{
	my ($op, $q, $lim) = @$spec;
	my $want = ordered($n1, 'loc_plain', $op, $q, $lim);
	is(ordered($n1, 'items', $op, $q, $lim), $want, "ORDER BY embedding $op '$q' LIMIT $lim on the distributed table equals the exact local twin (no index)");
	is(ordered($n3, 'items', $op, $q, $lim), $want, '... from another node');
}
is($n2->safe_psql('postgres', q{SELECT count(*) FROM public.items WHERE embedding <-> '[3,4,5]' < 3}), $n1->safe_psql('postgres', q{SELECT count(*) FROM public.loc WHERE embedding <-> '[3,4,5]' < 3}), 'a filter on the distance counts the same rows');
is($n1->safe_psql('postgres', q{SELECT sum(vector_dims(embedding)) FROM public.items}), '900', 'a function of the extension over every row');
my $plan = $n1->safe_psql('postgres', q{EXPLAIN (COSTS OFF) SELECT id FROM public.items ORDER BY embedding <-> '[3,4,5]', id LIMIT 5});
like($plan, qr/Kingres Distributed Scan/, 'without pushdown the statement is the complete scan: the rows are fetched and ordered on this node');
unlike($plan, qr/hnsw/, '... and the index is not used');
$plan = $n1->safe_psql('postgres', q{EXPLAIN (COSTS OFF) SELECT id FROM public.items WHERE id = 5 ORDER BY embedding <-> '[3,4,5]' LIMIT 5});
like($plan, qr/Kingres Remote Statement/, 'a statement with a condition on the distribution column goes to one group');
is($n1->safe_psql('postgres', q{SELECT id FROM public.items WHERE id = 5 ORDER BY embedding <-> '[3,4,5]' LIMIT 5}), '5', '... and answers');
# the index of a leaf is used on its node
{
	my ($leaf) = split /\n/, $n2->safe_psql('postgres', q{SELECT relname FROM pg_class WHERE relname ~ '^items_b[0-9]+$' AND relkind = 'r' ORDER BY 1 LIMIT 1});
	like($n2->safe_psql('postgres', "SET enable_seqscan = off; EXPLAIN (COSTS OFF) SELECT id FROM public.$leaf ORDER BY embedding <-> '[3,4,5]' LIMIT 3"), qr/Index Scan using .*(hnsw|embedding_idx)/, 'on its own node, the leaf uses its HNSW index');
}
# a reference table: the index is made on every node; a write that uses the type's input function is refused as not shippable (no partial write)
$n1->safe_psql('postgres', q{CREATE TABLE public.refv (id int PRIMARY KEY, e vector(3)); SELECT kingres.create_reference_table('public.refv'); CREATE INDEX refv_hnsw ON public.refv USING hnsw (e vector_l2_ops)});
is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam WHERE am.amname = 'hnsw' AND i.indrelid = 'public.refv'::regclass}) } @nodes), '1 1 1', 'a reference table has its HNSW index on every node');
$err = err_of($n1, q{INSERT INTO public.refv VALUES (1, '[1,2,3]')});
like($err, qr/cannot be run on every node.*not shippable/s, 'a write to a reference table that uses the vector type is refused until the pushdown of pgvector is built');
is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM public.refv}) } @nodes), '0 0 0', '... and no node has the row');

# a bucket move rebuilds the leaf and its indexes at the destination, and the answers do not change
{
	my $want = ordered($n1, 'items', '<->', '[3,4,5]', 10);
	my $bucket = $n1->safe_psql('postgres', q{SELECT kingres.bucket_for(1, 1)});
	my $src = $n1->safe_psql('postgres', "SELECT group_id FROM kingres.bucket_map WHERE colocation_id = 1 AND bucket = $bucket");
	my $dst = ($src + 1) % 3;
	my $id = $n1->safe_psql('postgres', "SELECT kingres.move_bucket(1, $bucket, $dst)");
	like($id, qr/^\d+$/, "bucket $bucket moves from group $src to group $dst (move $id)");
	like($n1->safe_psql('postgres', "SELECT phase FROM kingres.bucket_move WHERE move_id = $id"), qr/^(cleaning|done)$/, 'the data is moved and the map points to the destination (the source cleaning follows)');
	my $leaf = sprintf('items_b%04d', $bucket);
	is($nodes[$dst]->safe_psql('postgres', "SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam WHERE am.amname IN ('hnsw', 'ivfflat') AND i.indrelid = 'public.$leaf'::regclass"), '2', 'the leaf at the destination has both vector indexes');
	is(ordered($n1, 'items', '<->', '[3,4,5]', 10), $want, 'the answer is the same after the move');
	is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.items}), '300', '... and no row was lost');
}

# a table that already has the HNSW and IVFFlat indexes when it is made distributed or reference: the registry lists both access methods for tables (accessMethods),
# so the table rule of the report does not refuse them (KE005 "does not list for distributed and reference tables"); the leaves get the indexes on every node
$n1->safe_psql('postgres', q{
	CREATE TABLE public.pre (id int PRIMARY KEY, embedding vector(3));
	INSERT INTO public.pre SELECT i, ('[' || (i % 7) || ',' || (i % 11) || ',' || (i % 13) || ']')::vector FROM generate_series(1, 300) i;
	CREATE TABLE public.pre_plain AS SELECT * FROM public.pre;
	CREATE INDEX pre_hnsw ON public.pre USING hnsw (embedding vector_l2_ops);
	CREATE INDEX pre_ivf ON public.pre USING ivfflat (embedding vector_cosine_ops) WITH (lists = 3);
	CREATE TABLE public.pre_ref (id int PRIMARY KEY, e vector(3));
	INSERT INTO public.pre_ref SELECT id, embedding FROM public.pre WHERE id <= 40;
	CREATE INDEX pre_ref_hnsw ON public.pre_ref USING hnsw (e vector_l2_ops);
	CREATE INDEX pre_ref_ivf ON public.pre_ref USING ivfflat (e vector_l2_ops) WITH (lists = 2);
});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.table_change_report('distribute', 'public.pre', '{"column": "id"}') WHERE severity = 'blocker'}), '0', 'the report has no blocker for a table that has an HNSW and an IVFFlat index');
$err = err_of($n1, q{SELECT kingres.create_distributed_table('public.pre', 'id', bucket_count => 6)});
unlike($err, qr/ERROR/, 'create_distributed_table of a table that already has an HNSW and an IVFFlat index works');
is(eval { my $s = 0; $s += $_ for map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam WHERE am.amname IN ('hnsw', 'ivfflat') AND i.indrelid::regclass::text ~ '^(public\.)?pre_b[0-9]+$'}) } @nodes; $s }, '12', 'both indexes exist on the 6 leaves of the table (12 indexes over the groups)');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.pre}), '300', '... and the rows are all there');
is(ordered($n1, 'pre', '<->', '[3,4,5]', 10), ordered($n1, 'pre_plain', '<->', '[3,4,5]', 10), 'a query answers as the exact local twin does');
is(ordered($n3, 'pre', '<=>', '[1,2,3]', 8), ordered($n1, 'pre_plain', '<=>', '[1,2,3]', 8), '... from another node');
$err = err_of($n1, q{SELECT kingres.create_reference_table('public.pre_ref')});
unlike($err, qr/ERROR/, 'create_reference_table of a table that already has an HNSW and an IVFFlat index works');
is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam WHERE am.amname IN ('hnsw', 'ivfflat') AND i.indrelid = 'public.pre_ref'::regclass}) } @nodes), '2 2 2', 'a reference table has both indexes on every node');
{
	my $want = $n1->safe_psql('postgres', q{SELECT string_agg(id::text, ',' ORDER BY d, id) FROM (SELECT id, embedding <-> '[3,4,5]' AS d FROM public.pre_plain WHERE id <= 40 ORDER BY embedding <-> '[3,4,5]', id LIMIT 5) s});
	is(join(' ', map { $_->safe_psql('postgres', q{SELECT string_agg(id::text, ',' ORDER BY d, id) FROM (SELECT id, e <-> '[3,4,5]' AS d FROM public.pre_ref ORDER BY e <-> '[3,4,5]', id LIMIT 5) s}) } @nodes), join(' ', ($want) x 3), 'a reference table answers as the exact local twin does, on every node');
}
# a unique index or an exclusion constraint through these access methods: pgvector's methods cannot enforce either (PostgreSQL itself refuses them), so the rule of
# the report (unique_through_access_method) has nothing to refuse for them; the refusal comes before any distributed table is involved
like(err_of($n1, q{CREATE UNIQUE INDEX pre_u ON public.pre_plain USING hnsw (embedding vector_l2_ops)}), qr/access method "hnsw" does not support unique indexes/, 'a unique index through hnsw does not exist in PostgreSQL');
like(err_of($n1, q{ALTER TABLE public.pre_plain ADD CONSTRAINT pre_x EXCLUDE USING hnsw (embedding vector_l2_ops WITH =)}), qr/ERROR:  /, 'nor does an exclusion constraint through hnsw');
# the recall settings of the extension are forwarded to the group that runs a single-group statement
is($n1->safe_psql('postgres', q{SET hnsw.ef_search = 7; SET ivfflat.probes = 2; SELECT current_setting('hnsw.ef_search') || ' ' || current_setting('ivfflat.probes') FROM public.pre WHERE id = 5}), '7 2', 'a statement that goes to one group sees hnsw.ef_search and ivfflat.probes of the sending session');
is($n1->safe_psql('postgres', q{SELECT '[1]'::vector; SELECT string_agg(s, ',' ORDER BY s) FROM jsonb_array_elements_text(kingres.internal_registry_entry('vector') -> 'forwardedSettings') s}) =~ s/^.*\n//sr,
   $n1->safe_psql('postgres', q{SELECT '[1]'::vector; SELECT string_agg(name, ',' ORDER BY name) FROM pg_settings WHERE name ~ '^(hnsw|ivfflat)[.]'}) =~ s/^.*\n//sr, 'the registry forwards exactly the settings that pgvector 0.8.7 defines');
$n1->safe_psql('postgres', q{DROP TABLE public.pre; DROP TABLE public.pre_ref; DROP TABLE public.pre_plain});

# drop: refused while something depends on it, on this node or another; allowed after, on every node
$err = err_of($n1, q{SELECT kingres.switch_extension_off('vector')});
like($err, qr/ERROR:  KE008: extension vector is used by \d+ objects/, 'KE008 while tables use the type and the indexes');
like($err, qr/column embedding of table public\.items/, '... and lists the objects, the leaves of the other nodes included');
$err = err_of($n1, q{DROP EXTENSION vector});
like($err, qr/ERROR:  .*(KE008|depend)/s, 'the statement is refused too');
$n1->safe_psql('postgres', q{DROP TABLE public.loc; DROP TABLE public.loc_plain; DROP TABLE public.refv});
$err = err_of($n1, q{SELECT kingres.switch_extension_off('vector')});
like($err, qr/KE008.*items/s, 'the distributed table still uses it');
$n1->safe_psql('postgres', q{DROP TABLE public.items});
# the group that gave a bucket away keeps an orphan table (with the vector column) until the cleanup of the move: the type is still in use there
$err = err_of($n1, q{SELECT kingres.switch_extension_off('vector')});
like($err, qr/ERROR:  .*vector.* is used by \d+ objects on node \d/s, 'the orphan table of a moved bucket keeps the type in use on its node');
$n1->safe_psql('postgres', q{SELECT kingres.cleanup_moved_buckets(true)});
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('vector')});
is(everywhere(\@nodes, 'vector'), '- - -', 'DROP on every node once nothing depends on it');
is(join('', map { reg_row($_, 'vector') } @nodes), '', '... and the rows are gone');
is(problems($n1), '', 'check_cluster has nothing to say');

# add_node: with the extension (the node gets it before any table) and without it (refused, nothing changed)
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('vector')});
$n1->safe_psql('postgres', q{CREATE TABLE public.items (id int PRIMARY KEY, embedding vector(3)); SELECT kingres.create_distributed_table('public.items', 'id', bucket_count => 6)});
$n1->safe_psql('postgres', q{INSERT INTO public.items SELECT i, ('[' || i || ',1,1]')::vector FROM generate_series(1, 20) i});
my $n4 = make_node('bx4', extra => $LIBS);
$n4->safe_psql('postgres', q{CREATE EXTENSION kingres_shard});
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n4->host, $n4->port));
is(ext_at($n4, 'vector'), "0.8.7${AT}public", 'a node that is added gets vector at the registry version');
is(reg_row($n4, 'vector'), '0.8.7:managed', '... and its row');
is($n4->safe_psql('postgres', q{SELECT count(*) FROM pg_class WHERE relname = 'items'}), '1', '... before the distributed table, whose column has the type, is made there');
is(problems($n1), '', 'check_cluster has nothing to say about four nodes');
push @nodes, $n4;
my $n5 = make_node('bx5');
$n5->safe_psql('postgres', q{CREATE EXTENSION kingres_shard});
$n5->safe_psql('postgres', q{ALTER SYSTEM SET extension_control_path = '/nonexistent'});    # an installation without the files of the extensions
$n5->reload;
sleep 1;
$err = err_of($n1, sprintf("SELECT kingres.add_node('%s', %d)", $n5->host, $n5->port));
like($err, qr/ERROR:  KE004: the new node .* does not have version 0\.8\.7 of extension "vector"/, 'add_node of a node whose installation lacks the files is KE004 (files missing; another version stays KE003)');
is(ext_at($n5, 'vector'), '', '... and that node was not changed');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.node}), '4', '... nor registered');
release_node($n5);
$n1->safe_psql('postgres', q{DROP TABLE public.items});

# ============================================================================================================
# 3. pg_cron
# ============================================================================================================
$res = $n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('pg_cron', '1.5')});
like($res, qr/"version": "1\.5"/, 'pg_cron is switched on at SQL version 1.5');
is(everywhere(\@nodes, 'pg_cron'), "1.5${AT}pg_catalog - - -", 'it exists on the map group primary only (placement mapGroup)');
is(join(' ', map { reg_row($_, 'pg_cron') || '-' } @nodes), '1.5:managed - - -', '... and has its row there');
is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_namespace WHERE nspname = 'cron'}) } @nodes), '1 0 0 0', 'the cron schema is on node 1 only');
$n1->safe_psql('postgres', q{CREATE TABLE public.cron_log (id bigserial PRIMARY KEY, who text, port int, at timestamptz DEFAULT now())});
$n1->safe_psql('postgres', q{SELECT cron.schedule('tick', '1 seconds', $$INSERT INTO public.cron_log (who, port) SELECT current_user, current_setting('port')::int$$)});
ok($n1->poll_query_until('postgres', q{SELECT count(*) >= 2 FROM public.cron_log}), 'the job runs');
is($n1->safe_psql('postgres', q{SELECT DISTINCT port FROM public.cron_log}), $n1->port, '... on node 1, the map group primary');
is($n1->safe_psql('postgres', q{SELECT DISTINCT who FROM public.cron_log}), $n1->safe_psql('postgres', q{SELECT current_user}), '... as the role that scheduled it');
ok($n1->safe_psql('postgres', q{SELECT count(*) > 0 FROM cron.job_run_details WHERE status = 'succeeded'}) eq 't', 'cron.job_run_details says it succeeded');
is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'pg_cron launcher'}) } @nodes), '1 1 1 1', 'the launcher process runs wherever the library is loaded, but only node 1 has the job table');
my $before = $n2->safe_psql('postgres', q{SELECT count(*) FROM pg_class WHERE relname = 'cron_log'});
is($before, '0', 'the other nodes have nothing of the job: no table, no schema');
$err = err_of($n2, q{CREATE EXTENSION pg_cron});
is(everywhere(\@nodes, 'pg_cron'), "1.5${AT}pg_catalog - - -", 'CREATE EXTENSION typed on another node does not make a second scheduler');
# update 1.5 to 1.6 with the job in place
$res = $n1->safe_psql('postgres', q{SELECT kingres.update_extension('pg_cron', '1.6')});
like($res, qr/"version": "1\.6"/, 'update_extension(pg_cron, 1.6) from 1.5');
is(ext_at($n1, 'pg_cron'), "1.6${AT}pg_catalog", '... the extension is at 1.6');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM cron.job WHERE jobname = 'tick'}), '1', '... and the job is still scheduled');
is(reg_row($n1, 'pg_cron'), '1.6:managed', '... with the row at 1.6');
my $c0 = $n1->safe_psql('postgres', q{SELECT count(*) FROM public.cron_log});
ok($n1->poll_query_until('postgres', qq{SELECT count(*) > $c0 FROM public.cron_log}), '... and it still runs after the update');
# a job that writes a distributed table is routed like any session
$n1->safe_psql('postgres', q{CREATE TABLE public.cron_dist (id bigserial, who text, PRIMARY KEY (id)); SELECT kingres.create_distributed_table('public.cron_dist', 'id', bucket_count => 6)});
$n1->safe_psql('postgres', q{SELECT cron.schedule('dist', '1 seconds', $$INSERT INTO public.cron_dist (id, who) SELECT (extract(epoch from clock_timestamp()) * 1000)::bigint, 'job'$$)});
ok($n1->poll_query_until('postgres', q{SELECT count(*) >= 3 FROM public.cron_dist}), 'a job that writes a distributed table: the rows are written');
$n1->safe_psql('postgres', q{SELECT cron.unschedule('dist')});
is($n2->safe_psql('postgres', q{SELECT count(*) = (SELECT count(*) FROM public.cron_dist) FROM public.cron_dist}), 't', '... and seen the same from another node');
$n1->safe_psql('postgres', q{SELECT cron.unschedule('tick')});
# the roles: a job is a way to run as a role without a login, so who may schedule and as whom is tested
$n1->safe_psql('postgres', q{CREATE ROLE cron_user LOGIN; CREATE ROLE cron_nologin NOLOGIN; CREATE TABLE public.cron_who (who text, at timestamptz DEFAULT now()); GRANT INSERT ON public.cron_who TO cron_user, cron_nologin});
sub as_role
{
	my ($role, $sql) = @_;
	my ($rc, $out, $e) = run_sql($n1, $sql, extra_params => [ '-U', $role ]);
	return ($rc, $out, $e);
}
my ($rrc, $rout, $rerr) = as_role('cron_user', q{SELECT cron.schedule('mine', '1 seconds', 'SELECT 1')});
like($rerr, qr/permission denied for schema cron/, 'a role without USAGE on the schema cron cannot schedule');
$n1->safe_psql('postgres', q{GRANT USAGE ON SCHEMA cron TO cron_user});
($rrc, $rout, $rerr) = as_role('cron_user', q{SELECT cron.schedule('mine', '1 seconds', $$INSERT INTO public.cron_who (who) VALUES (current_user)$$)});
is($rrc, 0, 'a role with USAGE on the schema cron can schedule');
is($n1->safe_psql('postgres', q{SELECT username FROM cron.job WHERE jobname = 'mine'}), 'cron_user', '... as itself');
($rrc, $rout, $rerr) = as_role('cron_user', q{SELECT cron.schedule_in_database('other_user', '1 seconds', 'SELECT 1', 'postgres', 'kingres')});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM cron.job WHERE jobname = 'other_user'}), '0', 'it cannot schedule a job for another role');
ok($n1->poll_query_until('postgres', q{SELECT count(*) >= 1 FROM public.cron_who WHERE who = 'cron_user'}), 'its job runs as that role');
$rerr = err_of($n1, q{SELECT cron.schedule_in_database('nologin', '1 seconds', 'SELECT 1', 'postgres', 'cron_nologin')});
like($rerr, qr/role "cron_nologin" can not log in/, 'pg_cron refuses to schedule a job for a role that cannot log in; the pg_hba.conf rules do not apply to its jobs otherwise (background workers)');
$n1->safe_psql('postgres', q{SELECT cron.unschedule(jobid) FROM cron.job WHERE jobname = 'mine'});
$n1->safe_psql('postgres', q{REVOKE USAGE ON SCHEMA cron FROM cron_user; DROP TABLE public.cron_who; DROP ROLE cron_user; DROP ROLE cron_nologin});
# one database only
$n1->safe_psql('postgres', q{CREATE DATABASE other});
my ($rc, $out);
($rc, $out, $err) = run_one($n1, q{CREATE EXTENSION pg_cron}, 'other');
like($err, qr/can only create extension in database postgres/, 'pg_cron can be created in the database of cron.database_name only');
# the check of the cluster knows the placement (mapGroup): nothing is reported for an extension that lives on the map group primary only
is(problems($n1), '', 'check_cluster has nothing to say about an extension that lives on the map group primary only');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('pg_cron')});
is(everywhere(\@nodes, 'pg_cron'), '- - - -', 'switch_extension_off removes it');
is(join('', map { reg_row($_, 'pg_cron') } @nodes), '', '... with its row');
$n1->safe_psql('postgres', q{DROP TABLE public.cron_log; DROP TABLE public.cron_dist; DROP DATABASE other});

# ============================================================================================================
# 4. pgaudit
# ============================================================================================================
$res = $n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('pgaudit')});
like($res, qr/"state": "managed"/, 'pgaudit is switched on');
my $pgaudit_version = $major == 18 ? '18.1' : '19.0';
is(everywhere(\@nodes, 'pgaudit'), join(' ', ("${pgaudit_version}${AT}public") x 4), 'pgaudit is on every node, the added one included (placement perNode), at the version of this major');
is(join(' ', map { reg_row($_, 'pgaudit') } @nodes), join(' ', ("$pgaudit_version:managed") x 4), 'every node has its row');
$n1->safe_psql('postgres', q{CREATE TABLE public.aud (id int PRIMARY KEY, tag text); SELECT kingres.create_distributed_table('public.aud', 'id', bucket_count => 6)});
my @pos = map { -s $_->logfile } @nodes;
$n1->safe_psql('postgres', q{INSERT INTO public.aud SELECT i, 't' || i FROM generate_series(1, 30) i});
$n1->safe_psql('postgres', q{UPDATE public.aud SET tag = 'x' WHERE id < 5});
$n1->safe_psql('postgres', q{SELECT count(*) FROM public.aud});    # a read: pgaudit.log is 'write, ddl'
my @audit = map { my $i = $_; [ grep { /AUDIT: SESSION/ } split /\n/, PostgreSQL::Test::Utils::slurp_file($nodes[$i]->logfile, $pos[$i]) ] } 0 .. $#nodes;
ok(scalar(grep { /.pl LOG:  AUDIT: SESSION,\d+,\d+,WRITE,INSERT,TABLE,public\.aud,"INSERT INTO public\.aud SELECT i/ } @{ $audit[0] }), 'node 1 audits the statement that the client typed');
ok(scalar(grep { /WRITE,UPDATE,.*UPDATE public\.aud SET tag = 'x' WHERE id < 5/ } @{ $audit[0] }), '... the update too');
for my $i (1 .. 2)    # node 4 was added after the table and holds no bucket until a rebalance
{
	ok(scalar(grep { /kingres_shard LOG:  AUDIT: SESSION,\d+,\d+,WRITE,INSERT,TABLE,public\.aud,/ } @{ $audit[$i] }), 'node ' . ($i + 1) . ' audits the insert that the sharding extension sent it, as its own statement');
	ok(scalar(grep { /kingres_shard LOG:  AUDIT: SESSION,\d+,\d+,WRITE,UPDATE,TABLE,public\.aud,/ } @{ $audit[$i] }), '... and the update');
}
ok(!scalar(grep { /SELECT count\(\*\)/ } map { @$_ } @audit), 'a read is not audited with pgaudit.log = write, ddl');
# a setting of the audit is a setting of the node: changed on node 2 only, node 2 audits reads and the others do not
$n2->safe_psql('postgres', q{ALTER SYSTEM SET pgaudit.log = 'read, write, ddl'});
$n2->reload;
sleep 1;
@pos = map { -s $_->logfile } @nodes;
$n1->safe_psql('postgres', q{SELECT count(*) FROM public.aud});
my @reads = map { my $i = $_; scalar(grep { /AUDIT: SESSION.*READ,SELECT/ } split /\n/, PostgreSQL::Test::Utils::slurp_file($nodes[$i]->logfile, $pos[$i])) } 0 .. $#nodes;
is(join(' ', map { $_ ? 'reads' : 'none' } @reads), 'none reads none none', 'pgaudit.log is a setting of each node: only node 2 audits the fragment scan of a read');
$n2->safe_psql('postgres', q{ALTER SYSTEM RESET pgaudit.log});
$n2->reload;
# object auditing and a DDL on every node
$n1->safe_psql('postgres', q{CREATE TABLE public.aud2 (id int PRIMARY KEY, v int); SELECT kingres.create_distributed_table('public.aud2', 'id', bucket_count => 6)});
my @ddl = map { scalar(grep { /AUDIT: SESSION.*DDL,CREATE TABLE.*aud2/ } split /\n/, PostgreSQL::Test::Utils::slurp_file($_->logfile)) } @nodes;
ok($ddl[0] > 0, 'the CREATE TABLE of the client is audited as DDL on node 1');
ok($ddl[1] > 0 && $ddl[2] > 0, '... and the table that the router makes on the other nodes as DDL on those nodes');
$n1->safe_psql('postgres', q{DROP TABLE public.aud; DROP TABLE public.aud2});
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('pgaudit')});
is(join(' ', map { ext_at($_, 'pgaudit') || '-' } @nodes), '- - - -', 'switch_extension_off removes it from every node');
is(problems($n1), '', 'check_cluster has nothing to say');

# ============================================================================================================
# 5. The standby of the map group primary, promoted
# ============================================================================================================
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('vector'); SELECT kingres.switch_extension_on('pg_cron'); SELECT kingres.switch_extension_on('pgaudit')});
$n1->safe_psql('postgres', q{
	CREATE TABLE public.sb_vec (id int PRIMARY KEY, e vector(3));
	INSERT INTO public.sb_vec SELECT i, ('[' || (i % 5) || ',' || (i % 3) || ',' || (i % 7) || ']')::vector FROM generate_series(1, 100) i;
	CREATE INDEX sb_vec_hnsw ON public.sb_vec USING hnsw (e vector_l2_ops);
	CREATE TABLE public.sb_cron (id bigserial PRIMARY KEY, at timestamptz DEFAULT now());
});
$n1->safe_psql('postgres', q{SELECT cron.schedule('sb', '1 seconds', $$INSERT INTO public.sb_cron DEFAULT VALUES$$)});
ok($n1->poll_query_until('postgres', q{SELECT count(*) >= 2 FROM public.sb_cron}), 'before the failover the job runs on the primary');
my $sb = make_standby($n1, 'bx_sb');
wait_catchup($n1, $sb);
is($sb->safe_psql('postgres', q{SELECT pg_is_in_recovery()}), 't', 'the standby is in recovery');
is(ext_at($sb, 'pg_cron'), "1.6${AT}pg_catalog", '... and has the extension by replication');
my $c1 = $sb->safe_psql('postgres', q{SELECT count(*) FROM public.sb_cron});
sleep 3;
$n1->safe_psql('postgres', q{SELECT 1});
wait_catchup($n1, $sb);
cmp_ok($sb->safe_psql('postgres', q{SELECT count(*) FROM public.sb_cron}), '>=', $c1, 'the standby replays the rows that the primary writes (it writes none itself)');
is($sb->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'pg_cron launcher'}), '0', 'the scheduler is not started on a node in recovery');
# the primary goes away; the standby is promoted
$n1->stop('immediate');
promote_standby($sb);
my $c2 = $sb->safe_psql('postgres', q{SELECT count(*) FROM public.sb_cron});
ok($sb->poll_query_until('postgres', qq{SELECT count(*) > $c2 FROM public.sb_cron}), 'after the promotion the scheduler runs the job on the promoted node');
is($sb->safe_psql('postgres', q{SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'pg_cron launcher'}), '1', '... its launcher is started by the promotion');
is($sb->safe_psql('postgres', q{SET enable_seqscan = off; SELECT count(*) FROM (SELECT id FROM public.sb_vec ORDER BY e <-> '[2,1,3]' LIMIT 4) s}), '4', 'the HNSW index is used on the promoted node');
like($sb->safe_psql('postgres', q{SET enable_seqscan = off; EXPLAIN (COSTS OFF) SELECT id FROM public.sb_vec ORDER BY e <-> '[2,1,3]' LIMIT 4}), qr/Index Scan using sb_vec_hnsw/, '... in the plan');
my $spos = -s $sb->logfile;
$sb->safe_psql('postgres', q{CREATE TABLE public.sb_aud (id int)});
ok(scalar(grep { /AUDIT: SESSION.*DDL,CREATE TABLE.*sb_aud/ } split /\n/, PostgreSQL::Test::Utils::slurp_file($sb->logfile, $spos)), 'pgaudit audits on the promoted node');

done_testing();
