# The code of a table owner in reference, distributed and user-partitioned tables runs as the owner while a node joins the cluster; the node gets
# the tables, the owners and the privileges as they are here, and nothing is left of a call that fails.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster make_node run_sql owner_code_setup owner_code_table owner_code_add owner_code_runs);

my %opt = (logical => 1, recovery_interval => 2);
my @nodes = make_cluster('an', 2, %opt);
my ($n1) = @nodes;
my $n3 = make_node('an3', %opt);
my @all = (@nodes, $n3);
owner_code_setup(@all);
$_->safe_psql('postgres', 'CREATE ROLE acl_a LOGIN; CREATE ROLE acl_b LOGIN') for @all;

owner_code_table($n1, 'r', 100);
$n1->safe_psql('postgres', "SELECT kingres.create_reference_table('public.r')");
owner_code_add($n1, 'r');
owner_code_table($n1, 't', 100);
$n1->safe_psql('postgres', "SELECT kingres.create_distributed_table('public.t', 'id', bucket_count => 4)");
owner_code_add($n1, 't');

# Names that read like parts of a statement, in schemas where the owner may not create (s) and may (w), with functions of another schema.
my $s = '"s.a ON b"';
my $w = '"w ""ON"" .x"';
$_->safe_psql('postgres', "CREATE SCHEMA $s; CREATE SCHEMA $w; GRANT USAGE, CREATE ON SCHEMA $s, $w TO own_u") for @nodes;
for my $sc ($s, $w)
{
	for my $kind ('ref', 'dist', 'part')
	{
		my $t = qq{$sc."$kind ON x.y""z"};
		my $ix = qq{"i ON $kind.""c USING "};
		my $day = $kind eq 'part' ? ', day date NOT NULL DEFAULT DATE \'2026-01-05\'' : '';
		my $pk = $kind eq 'part' ? 'id, day' : 'id';
		my $by = $kind eq 'part' ? ' PARTITION BY RANGE (day)' : '';
		$n1->safe_psql('postgres', qq{SET ROLE own_u;
			CREATE TABLE $t (id int NOT NULL, v int, note text DEFAULT ' ON x USING ', k serial$day, PRIMARY KEY ($pk))$by;});
		$n1->safe_psql('postgres', qq{SET ROLE own_u; CREATE TABLE $sc."${kind}_p1" PARTITION OF $t FOR VALUES FROM ('2026-01-01') TO ('2026-02-01')})
		  if $kind eq 'part';
		$n1->safe_psql('postgres', "INSERT INTO $t (id, v) SELECT g, g FROM generate_series(1, 20) g");
		$n1->safe_psql('postgres', $kind eq 'ref' ? "SELECT kingres.create_reference_table(\$q\$$t\$q\$)"
			: "SELECT kingres.create_distributed_table(\$q\$$t\$q\$, 'id', bucket_count => 4)");
		$n1->safe_psql('postgres', qq{SET ROLE own_u;
			CREATE INDEX $ix ON $t (v) WHERE public.oc_pred(1) AND note <> ' ON $sc USING ';
			CREATE INDEX ON $t ((public.oc_expr(1) + public.oc_expr(v)));
			ALTER TABLE $t ADD CONSTRAINT "c ON ""k." CHECK (public.oc_check(v));});
	}
	$_->safe_psql('postgres', "GRANT USAGE ON SCHEMA $sc TO acl_a WITH GRANT OPTION; SET ROLE acl_a; GRANT USAGE ON SCHEMA $sc TO acl_b") for @nodes;
	$n1->safe_psql('postgres', qq{GRANT SELECT ON $sc."dist ON x.y""z" TO acl_a WITH GRANT OPTION;
		SET ROLE acl_a; GRANT SELECT ON $sc."dist ON x.y""z" TO acl_b; GRANT SELECT (v) ON $sc."dist ON x.y""z" TO acl_b;});
}
$_->safe_psql('postgres', "REVOKE CREATE ON SCHEMA public FROM own_u; REVOKE CREATE ON SCHEMA $s FROM own_u") for @nodes;
$n3->safe_psql('postgres', 'REVOKE CREATE ON SCHEMA public FROM own_u');

# What a node holds of the tables: owners, privileges with their grantors, indexes, constraints and column defaults.
my $held = q{
	WITH sc AS (SELECT oid, nspname, nspowner, nspacl FROM pg_namespace WHERE nspname IN ('public', 's.a ON b', 'w "ON" .x')),
	rel AS (SELECT c.* FROM pg_class c JOIN sc ON sc.oid = c.relnamespace
	         WHERE c.relname LIKE '% ON %' AND c.relkind IN ('r', 'p') AND NOT c.relispartition OR c.relname IN ('r', 't'))
	SELECT line FROM (
	 SELECT 'schema ' || nspname || ' ' || pg_get_userbyid(nspowner) || ' ' || coalesce((SELECT string_agg(a::text, ',' ORDER BY a::text) FROM unnest(nspacl) a), '') AS line FROM sc
	 UNION ALL SELECT 'table ' || oid::regclass::text || ' ' || pg_get_userbyid(relowner) || ' ' || coalesce((SELECT string_agg(a::text, ',' ORDER BY a::text) FROM unnest(relacl) a), '') FROM rel
	 UNION ALL SELECT 'column ' || r.oid::regclass::text || ' ' || a.attname || ' ' || (SELECT string_agg(x::text, ',' ORDER BY x::text) FROM unnest(a.attacl) x) FROM rel r JOIN pg_attribute a ON a.attrelid = r.oid AND a.attacl IS NOT NULL
	 UNION ALL SELECT 'index ' || replace(pg_get_indexdef(i.indexrelid), ' ON ONLY ', ' ON ') FROM rel r JOIN pg_index i ON i.indrelid = r.oid
	 UNION ALL SELECT 'constraint ' || r.oid::regclass::text || ' ' || k.conname || ' ' || pg_get_constraintdef(k.oid) FROM rel r JOIN pg_constraint k ON k.conrelid = r.oid AND k.contype <> 'n'
	 UNION ALL SELECT 'default ' || r.oid::regclass::text || ' ' || pg_get_expr(d.adbin, d.adrelid) FROM rel r JOIN pg_attrdef d ON d.adrelid = r.oid
	) x ORDER BY line};
my $steps = "SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'kingres\\_step%'";
my $add = sprintf("SELECT kingres.add_node('%s', %d)", $n3->host, $n3->port);

# A table of the same name is on the new node: the call fails when the table made for it is moved there.
$n3->safe_psql('postgres', 'CREATE TABLE public.t (x int)');
owner_code_runs(@all);
my ($rc, $out, $err) = run_sql($n1, $add);
isnt($rc, 0, 'add_node fails when a name is taken on the new node');
like($err, qr/relation "t" already exists/, 'and says which');
is($n3->safe_psql('postgres', $steps), '0', 'no schema of a step is left');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM kingres.node'), '2', 'the node is not registered');
is(owner_code_runs(@all), '', 'the failed call: the code of the owner ran only as the owner');
$n3->safe_psql('postgres', 'DROP TABLE public.t');

($rc, $out, $err) = run_sql($n1, $add);
is($rc, 0, 'add_node succeeds') or diag($err);
is(owner_code_runs(@all), '', 'add_node: the code of the owner ran only as the owner');
is($n3->safe_psql('postgres', $steps), '0', 'no schema of a step is left after a success');
is($n3->safe_psql('postgres', $held), $n1->safe_psql('postgres', $held), 'owners, privileges, grantors, indexes and constraints are those of the cluster');
is($n3->safe_psql('postgres', 'SELECT count(*), sum(g) FROM public.r'), '100|5150', 'the reference table has its rows on the new node');
is($n3->safe_psql('postgres', qq{SELECT count(*) FROM $s."ref ON x.y""z"}), '20', 'and the other reference table');
my $col = $n1->safe_psql('postgres', "SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.t'::regclass");
my $group = $n1->safe_psql('postgres', 'SELECT max(group_id) FROM kingres.node');
owner_code_runs(@all);
($rc, $out, $err) = run_sql($n1, "SELECT kingres.move_bucket($col, 0, $group)");
is($rc, 0, 'a move to the new node succeeds') or diag($err);
is(owner_code_runs(@all), '', 'the move: the code of the owner ran only as the owner');
is($n1->safe_psql('postgres', 'SELECT count(*) FROM public.t'), '100', 'the rows are there');
done_testing();
