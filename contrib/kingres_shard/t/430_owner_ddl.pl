# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# DDL of a table owner who is not a superuser (issue 124).  The table is distributed by a superuser; its bucket partitions must
# belong to the owner of the table, so that the owner can run every supported ALTER TABLE, RENAME and CREATE INDEX.  A role that
# does not own the table is refused.  Partitions that a release before 0.6.0 left with another owner are given to the owner of
# the table by the first such statement of the owner.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql prepared_count);

my @nodes = make_cluster('ow', 3);
my ($n1) = @nodes;

for my $n (@nodes)
{
	$n->safe_psql('postgres', q{
		CREATE ROLE own_u LOGIN; CREATE ROLE other_u LOGIN; CREATE ROLE next_u LOGIN; GRANT next_u TO own_u;
		GRANT CREATE ON SCHEMA public TO own_u, next_u;
		-- the function of an index expression runs as the owner of the partition, which is the owner of the table
		CREATE FUNCTION public.spy(int) RETURNS int IMMUTABLE LANGUAGE plpgsql AS
		  'BEGIN IF current_user <> ''own_u'' THEN RAISE EXCEPTION ''partition not owned by the table owner''; END IF; RETURN $1; END';
	});
}
$n1->safe_psql('postgres', q{
	CREATE TABLE public.acc (id int, k int, b int, c text, PRIMARY KEY (id, k));
	CREATE TABLE public.ref (id int PRIMARY KEY);
	CREATE TABLE public.old (id int PRIMARY KEY, b int);
	CREATE TABLE public.part (id int, d date, b int) PARTITION BY RANGE (d);
	CREATE TABLE public.part_a PARTITION OF public.part FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
	ALTER TABLE public.acc OWNER TO own_u; ALTER TABLE public.ref OWNER TO own_u; ALTER TABLE public.old OWNER TO own_u;
	ALTER TABLE public.part OWNER TO own_u; ALTER TABLE public.part_a OWNER TO own_u;
	INSERT INTO public.ref VALUES (1), (2);
	INSERT INTO public.acc SELECT g, 1, g, 'c' || g FROM generate_series(1, 30) g;
	INSERT INTO public.old SELECT g, g FROM generate_series(1, 30) g;
	SELECT kingres.create_distributed_table('public.acc', 'id', bucket_count => 9);
	SELECT kingres.create_reference_table('public.ref');
	SELECT kingres.create_distributed_table('public.old', 'id', bucket_count => 9);
	SELECT kingres.create_distributed_table('public.part', 'id', bucket_count => 6);
});

sub as { my ($role, $sql) = @_; return run_sql($n1, $sql, extra_params => [ '-U', $role ]); }
sub ok_as
{
	my ($role, $sql, $label) = @_;
	my ($rc, $out, $err) = as($role, $sql);
	is($err, '', "$role: $label") or diag($err);
}
sub refused_as
{
	my ($role, $sql, $re, $label) = @_;
	my ($rc, $out, $err) = as($role, $sql);
	like($err, $re, "$role: $label is refused");
}

# Every relation of the tree of a table (but not the table) that another role than the owner of the table holds, on every node.
sub strays
{
	my ($table) = @_;
	my $sql = qq{
		WITH RECURSIVE t(oid) AS (SELECT '$table'::regclass::oid UNION ALL SELECT i.inhrelid FROM pg_inherits i JOIN t ON i.inhparent = t.oid)
		SELECT count(*) FROM t JOIN pg_class c ON c.oid = t.oid
		 WHERE c.relowner <> (SELECT relowner FROM pg_class WHERE oid = '$table'::regclass)};
	return join(',', map { $_->safe_psql('postgres', $sql) } @nodes);
}

sub shape
{
	my ($table) = @_;
	my $sql = qq{
		WITH RECURSIVE t(oid) AS (SELECT '$table'::regclass::oid UNION ALL SELECT i.inhrelid FROM pg_inherits i JOIN t ON i.inhparent = t.oid)
		SELECT string_agg(DISTINCT x, ' | ' ORDER BY x) FROM (
		  SELECT string_agg(a.attname || ':' || format_type(a.atttypid, a.atttypmod) || ':' || a.attnotnull, ',' ORDER BY a.attnum) AS x
		    FROM t JOIN pg_attribute a ON a.attrelid = t.oid AND a.attnum > 0 AND NOT a.attisdropped GROUP BY t.oid) s};
	my @o = map { $_->safe_psql('postgres', $sql) } @nodes;
	return ($o[0] eq $o[1] && $o[1] eq $o[2]) ? $o[0] : "DIFFERENT: @o";
}

for my $t (qw(public.acc public.old public.part))
{
	is(strays($t), '0,0,0', "$t: every partition belongs to the owner of the table after distribution");
}

# the supported forms, as the owner
ok_as('own_u', "ALTER TABLE public.acc ADD COLUMN tier text NOT NULL DEFAULT 'standard'", 'ADD COLUMN with a default');
ok_as('own_u', 'ALTER TABLE public.acc ADD COLUMN extra int', 'ADD COLUMN');
ok_as('own_u', 'ALTER TABLE public.acc ALTER COLUMN extra SET DEFAULT 5', 'SET DEFAULT');
ok_as('own_u', 'ALTER TABLE public.acc ALTER COLUMN extra DROP DEFAULT', 'DROP DEFAULT');
ok_as('own_u', 'ALTER TABLE public.acc ALTER COLUMN b SET NOT NULL', 'SET NOT NULL');
ok_as('own_u', 'ALTER TABLE public.acc ALTER COLUMN b DROP NOT NULL', 'DROP NOT NULL');
ok_as('own_u', 'ALTER TABLE public.acc ADD CONSTRAINT acc_b_pos CHECK (b > 0)', 'ADD CHECK');
ok_as('own_u', 'ALTER TABLE public.acc ADD CONSTRAINT acc_b_nv CHECK (b > 0) NOT VALID', 'ADD CHECK NOT VALID');
ok_as('own_u', 'ALTER TABLE public.acc VALIDATE CONSTRAINT acc_b_nv', 'VALIDATE CONSTRAINT');
ok_as('own_u', 'ALTER TABLE public.acc ADD CONSTRAINT acc_u UNIQUE (id, c)', 'ADD UNIQUE');
ok_as('own_u', 'ALTER TABLE public.acc DROP CONSTRAINT acc_u', 'DROP CONSTRAINT');
ok_as('own_u', 'ALTER TABLE public.acc ADD CONSTRAINT acc_fk FOREIGN KEY (k) REFERENCES public.ref (id)', 'ADD FOREIGN KEY');
ok_as('own_u', 'ALTER TABLE public.acc DROP COLUMN extra', 'DROP COLUMN');
ok_as('own_u', 'ALTER TABLE public.acc RENAME COLUMN c TO label', 'RENAME COLUMN');
ok_as('own_u', 'ALTER TABLE public.acc RENAME TO acc2', 'RENAME TO');
ok_as('own_u', 'ALTER TABLE public.acc2 RENAME TO acc', 'RENAME TO, back');
ok_as('own_u', 'CREATE INDEX acc_spy ON public.acc (public.spy(b))', 'CREATE INDEX with an expression');
ok_as('own_u', 'DROP INDEX public.acc_spy', 'DROP INDEX');
ok_as('own_u', "COMMENT ON COLUMN public.acc.b IS 'x'", 'COMMENT');
ok_as('own_u', 'GRANT SELECT ON public.acc TO other_u', 'GRANT');
ok_as('own_u', 'REVOKE SELECT ON public.acc FROM other_u', 'REVOKE');
ok_as('own_u', 'ALTER TABLE public.ref ADD COLUMN n int', 'ADD COLUMN of a reference table');
ok_as('own_u', 'ALTER TABLE public.part ADD COLUMN z int', 'ADD COLUMN of a user-partitioned table');
ok_as('own_u', 'ALTER TABLE public.part RENAME COLUMN z TO zz', 'RENAME COLUMN of a user-partitioned table');
is(shape('public.acc'), 'id:integer:true,k:integer:true,b:integer:false,label:text:false,tier:text:true', 'acc: the same shape in every partition on every node');
is(shape('public.part'), 'id:integer:false,d:date:false,b:integer:false,zz:integer:false', 'part: the same shape in every partition on every node');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM public.acc WHERE tier = 'standard'}), '30', 'the rows have the default');

# a role that does not own the table
my $before = shape('public.acc');
for my $case (
	[ 'ALTER TABLE public.acc ADD COLUMN evil int', 'ADD COLUMN' ],
	[ 'ALTER TABLE public.acc DROP COLUMN b', 'DROP COLUMN' ],
	[ 'ALTER TABLE public.acc RENAME COLUMN b TO bb', 'RENAME COLUMN' ],
	[ 'ALTER TABLE public.acc RENAME TO stolen', 'RENAME TO' ],
	[ 'ALTER TABLE public.acc OWNER TO other_u', 'OWNER TO' ],
	[ 'CREATE INDEX ON public.acc (b)', 'CREATE INDEX' ],
	[ 'TRUNCATE public.acc', 'TRUNCATE' ],
	[ 'DROP TABLE public.acc', 'DROP TABLE' ])
{
	refused_as('other_u', $case->[0], qr/must be owner|permission denied/, $case->[1]);
}
is(shape('public.acc'), $before, 'nothing changed');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.acc'), '30', 'the rows are there');

# a superuser
my $super = $n1->safe_psql('postgres', 'SELECT current_user');
ok_as($super, 'ALTER TABLE public.acc ADD COLUMN su int', 'ADD COLUMN by a superuser');
ok_as($super, 'ALTER TABLE public.acc DROP COLUMN su', 'DROP COLUMN by a superuser');
is(strays('public.acc'), '0,0,0', 'the partitions still belong to the owner');

# OWNER TO reaches every level
ok_as('own_u', 'ALTER TABLE public.part OWNER TO next_u', 'OWNER TO');
is(strays('public.part'), '0,0,0', 'every level of the user-partitioned table follows the new owner');
is($n1->safe_psql('postgres', q{SELECT pg_get_userbyid(relowner) FROM pg_class WHERE oid = 'public.part'::regclass}), 'next_u', 'the owner is new');
ok_as('next_u', 'ALTER TABLE public.part ADD COLUMN w int', 'the new owner can add a column');

# a table that an older release distributed: its partitions have another owner
for my $n (@nodes)
{
	my $alter = $n->safe_psql('postgres', qq{SELECT string_agg(format('ALTER TABLE %s OWNER TO %I;', inhrelid::regclass, '$super'), ' ') FROM pg_inherits WHERE inhparent = 'public.old'::regclass});
	$n->safe_psql('postgres', "SET kingres_shard.enable_routing = off; $alter") if defined $alter && $alter ne '';
}
isnt(strays('public.old'), '0,0,0', 'the old layout is set up');
refused_as('other_u', 'ALTER TABLE public.old ADD COLUMN evil int', qr/must be owner/, 'ADD COLUMN on an old table');
isnt(strays('public.old'), '0,0,0', 'a refused statement changes no ownership');
ok_as('own_u', 'CREATE INDEX old_spy ON public.old (public.spy(b))', 'CREATE INDEX on an old table');
is(strays('public.old'), '0,0,0', 'the partitions of the old table now belong to its owner, on every node');
ok_as('own_u', "ALTER TABLE public.old ADD COLUMN tier text DEFAULT 'x'", 'ADD COLUMN on an old table');
is(prepared_count($n1), '0', 'nothing is left prepared');

done_testing();
