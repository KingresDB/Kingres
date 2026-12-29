# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# ALTER TABLE ... ALTER COLUMN ... TYPE on distributed and reference tables (issue 130): every node rewrites its own partitions
# in one two-phase transaction, or none does; the statements whose result could differ between nodes are refused.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql prepared_count);

my @nodes = make_cluster('ty', 3, extra => "shared_preload_libraries = 'kingres_shard,kingres_columnar,kingres_ledger'\nkingres_ledger.block_interval = 0\n");
my ($n1, $n2, $n3) = @nodes;

for my $n (@nodes)
{
	$n->safe_psql('postgres', q{
		CREATE ROLE own_u LOGIN; CREATE ROLE other_u LOGIN; GRANT CREATE ON SCHEMA public TO own_u;
		CREATE TYPE public.mood AS ENUM ('ok', 'bad');
		CREATE FUNCTION public.twice(int) RETURNS int IMMUTABLE LANGUAGE sql AS 'SELECT $1 * 2';
		CREATE EXTENSION kingres_columnar;
	});
}
$n1->safe_psql('postgres', q{
	CREATE EXTENSION kingres_ledger;
	CREATE TABLE public.o (id int, org int, amount numeric(18,2) NOT NULL CHECK (amount > 0), qty int DEFAULT 7, code varchar(8), txt text, ts timestamp, g int GENERATED ALWAYS AS (org * 2) STORED, PRIMARY KEY (org, id));
	CREATE INDEX o_qty ON public.o (qty);
	CREATE TABLE public.ch (org int, id int, oid int, PRIMARY KEY (org, id));
	CREATE TABLE public.ref (id int PRIMARY KEY, label varchar(10));
	CREATE TABLE public.col (id int, v int) USING columnar;
	CREATE TABLE public.led (id int PRIMARY KEY, v int);
	ALTER TABLE public.o OWNER TO own_u; ALTER TABLE public.ch OWNER TO own_u; ALTER TABLE public.ref OWNER TO own_u; ALTER TABLE public.col OWNER TO own_u; ALTER TABLE public.led OWNER TO own_u;
	INSERT INTO public.o SELECT g, g % 8, g + 0.25, g, 'c' || g, g::text, timestamp '2026-03-01 12:00' + g * interval '1 hour' FROM generate_series(1, 96) g;
	INSERT INTO public.ch SELECT g % 8, g, g FROM generate_series(1, 96) g;
	INSERT INTO public.ref VALUES (1, 'a'), (2, 'b');
	INSERT INTO public.col SELECT g, g FROM generate_series(1, 200) g;
	SELECT kingres.create_distributed_table('public.o', 'org', bucket_count => 12);
	SELECT kingres.create_distributed_table('public.ch', 'org', colocate_with => 'public.o');
	SELECT kingres.create_reference_table('public.ref');
	SELECT kingres.create_distributed_table('public.col', 'id', colocate_with => 'public.o');
	SELECT kingres.create_reference_table('public.led');
});

sub as { my ($role, $sql) = @_; return run_sql($n1, $sql, extra_params => [ '-U', $role ]); }
sub ok_ddl
{
	my ($sql, $label) = @_;
	my ($rc, $out, $err) = as('own_u', $sql);
	is($err, '', $label) or diag($err);
	is(prepared_count($n1) + prepared_count($n2) + prepared_count($n3), 0, "$label: nothing left prepared");
}
sub types
{
	my ($table) = @_;
	# the types of every relation of the tree on every node, one line per different shape
	my $sql = qq{
		WITH RECURSIVE t(oid) AS (SELECT '$table'::regclass::oid UNION ALL SELECT i.inhrelid FROM pg_inherits i JOIN t ON i.inhparent = t.oid)
		SELECT string_agg(DISTINCT x, ' | ' ORDER BY x) FROM (
		  SELECT string_agg(a.attname || ':' || format_type(a.atttypid, a.atttypmod), ',' ORDER BY a.attnum) AS x
		    FROM t JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum > 0 AND NOT a.attisdropped GROUP BY t.oid) s};
	my @o = map { $_->safe_psql('postgres', $sql) } @nodes;
	return ($o[0] eq $o[1] && $o[1] eq $o[2]) ? $o[0] : "DIFFERENT: @o";
}
sub data
{
	my ($q) = @_;
	my @o = map { $_->safe_psql('postgres', $q) } @nodes;
	return ($o[0] eq $o[1] && $o[1] eq $o[2]) ? $o[0] : "DIFFERENT: @o";
}
sub refused
{
	my ($role, $sql, $re, $label) = @_;
	my $before = types('public.o') . types('public.ref') . types('public.ch');
	my ($rc, $out, $err) = as($role, $sql);
	like($err, $re, "$label is refused");
	is(types('public.o') . types('public.ref') . types('public.ch'), $before, "$label changed nothing on any node");
}

my $sum = 'SELECT count(*) || \',\' || sum(amount) || \',\' || sum(qty) FROM public.o';
my $want = data($sum);

# the forms that work
ok_ddl('ALTER TABLE public.o ALTER COLUMN amount TYPE numeric(20,2)', 'numeric(18,2) to numeric(20,2), the statement of the report');
ok_ddl('ALTER TABLE public.o ALTER COLUMN qty TYPE bigint', 'int to bigint: index and default follow');
ok_ddl('ALTER TABLE public.o ALTER COLUMN code TYPE varchar(16)', 'a wider varchar');
ok_ddl('ALTER TABLE public.o ALTER COLUMN txt TYPE int USING txt::int', 'text to int with USING');
ok_ddl('ALTER TABLE public.o ALTER COLUMN txt TYPE bigint USING coalesce(txt, 0) + qty::int', 'USING with other columns');
ok_ddl('ALTER TABLE public.o ALTER COLUMN g TYPE bigint', 'a generated column');
{
	local $ENV{PGTZ} = 'Asia/Tehran';
	ok_ddl('ALTER TABLE public.o ALTER COLUMN ts TYPE timestamptz', 'timestamp to timestamptz in the time zone of the session');
}
is(types('public.o'), 'id:integer,org:integer,amount:numeric(20,2),qty:bigint,code:character varying(16),txt:bigint,ts:timestamp with time zone,g:bigint', 'every partition on every node has the new types');
is(data($sum), $want, 'the rows and sums are the same, read through every node');
is(data(q{SELECT extract(epoch FROM min(ts))::bigint FROM public.o}), '1772357400', 'the conversion used the session time zone on every node');
is(data(q{SELECT sum(txt) FROM public.o}), '9312', 'the USING values are right');
is(data(q{SELECT count(*) FROM pg_indexes WHERE schemaname = 'public' AND tablename LIKE 'o\_b%' AND indexname LIKE '%qty%'}) ne '0', 1, 'the index is rebuilt on the partitions');

# co-located foreign keys: PostgreSQL decides, on every node
ok_ddl('ALTER TABLE public.ch ADD CONSTRAINT ch_fk FOREIGN KEY (org, oid) REFERENCES public.o (org, id)', 'a co-located foreign key');
ok_ddl('ALTER TABLE public.ch ALTER COLUMN oid TYPE bigint', 'a type that still matches (int8 to int4)');
refused('own_u', 'ALTER TABLE public.ch ALTER COLUMN oid TYPE text', qr/cannot be implemented/, 'a type the foreign key cannot use');
my ($rc, $out, $err) = run_sql($n1, 'INSERT INTO public.ch VALUES (1, 1000, 5000)');
like($err, qr/foreign key/, 'the foreign key is still enforced');

# reference tables
ok_ddl('ALTER TABLE public.ref ALTER COLUMN label TYPE text', 'a reference table');
is(types('public.ref'), 'id:integer,label:text', 'every copy has the new type');

# columnar
ok_ddl('ALTER TABLE public.col ALTER COLUMN v TYPE bigint', 'a columnar table is rewritten');
is(data('SELECT count(*) || \',\' || sum(v) FROM public.col'), '200,20100', 'its rows are kept');
is(data(q{SELECT DISTINCT am.amname FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid JOIN pg_am am ON am.oid = c.relam WHERE i.inhparent = 'public.col'::regclass}), 'columnar', 'and stays columnar');

# refusals
refused('own_u', 'ALTER TABLE public.o ALTER COLUMN org TYPE bigint', qr/distribution column/, 'the distribution column');
my $using = qr/this change of the type of column .* is not supported/;
refused('own_u', 'ALTER TABLE public.o ALTER COLUMN amount TYPE numeric(20,2) USING amount + random()::numeric', $using, 'a volatile USING');
refused('own_u', 'ALTER TABLE public.o ALTER COLUMN ts TYPE timestamptz USING now()', $using, 'USING now()');
refused('own_u', "ALTER TABLE public.o ALTER COLUMN ts TYPE timestamptz USING 'now'::timestamptz", $using, "USING 'now'");
refused('own_u', "ALTER TABLE public.o ALTER COLUMN ts TYPE timestamptz USING coalesce(ts, 'today')", $using, "USING with 'today' as a constant");
refused('own_u', 'ALTER TABLE public.o ALTER COLUMN txt TYPE int USING public.twice(txt::int)', $using, 'a function of a user in USING');
refused('own_u', 'ALTER TABLE public.o ALTER COLUMN code TYPE timestamptz USING code::timestamptz', $using, 'text to timestamptz of the values');
refused('own_u', 'ALTER TABLE public.o ALTER COLUMN amount TYPE money', $using, 'money');
refused('other_u', 'ALTER TABLE public.o ALTER COLUMN amount TYPE numeric(22,2)', qr/must be owner/, 'a role that does not own the table');
refused('other_u', 'ALTER TABLE public.o ALTER COLUMN amount TYPE numeric(22,2) USING public.twice(1)', qr/must be owner/, 'a role that does not own the table, with USING');

# all or nothing: one value that cannot be converted
$n1->safe_psql('postgres', "UPDATE public.o SET code = '1'; UPDATE public.o SET code = 'x' WHERE org = 3 AND id = 3");
refused('own_u', 'ALTER TABLE public.o ALTER COLUMN code TYPE int USING code::int', qr/invalid input syntax/, 'a value that cannot be converted');

# ledger protection: a ledger table cannot be distributed (t/272), and a distributed or reference table cannot be put under the ledger,
# so there is no distributed table whose column type the ledger would have to protect
for my $t (qw(public.ch public.led))
{
	($rc, $out, $err) = run_sql($n1, "SELECT kingres.ledger_enable('$t', 'append_only')");
	isnt($rc, 0, "ledger_enable of $t is refused");
}

# a node that is down
$n3->stop;
($rc, $out, $err) = as('own_u', 'ALTER TABLE public.o ALTER COLUMN amount TYPE numeric(24,2)');
like($err, qr/could not connect|connect/i, 'a node that is down refuses the change');
$n3->start;
like(types('public.o'), qr/^id:integer,org:integer,amount:numeric\(20,2\)/, 'nothing changed on any node');
is(data($sum), $want, 'the rows are the same');

# a superuser
($rc, $out, $err) = run_sql($n1, 'ALTER TABLE public.o ALTER COLUMN amount TYPE numeric(24,2)');
is($err, '', 'a superuser');
like(types('public.o'), qr/amount:numeric\(24,2\)/, 'changed everywhere');

done_testing();
