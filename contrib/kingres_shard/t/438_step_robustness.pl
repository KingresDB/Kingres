# A move and a split while the code of the owner fails, takes names in the schema of the step, or the owner of the table is changed.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use IPC::Run ();
use KingresShardTest qw(make_cluster run_sql wait_for_fault_file);

my @nodes = make_cluster('sr', 2, logical => 1, recovery_interval => 2);
my ($n1) = @nodes;
# the functions do what the rows of public.what on the node say
for my $n (@nodes)
{
	$n->safe_psql('postgres', q{CREATE ROLE own_u LOGIN; CREATE ROLE other_u LOGIN;
		GRANT CREATE ON SCHEMA public TO own_u, other_u; GRANT own_u TO other_u;
		CREATE SCHEMA own_s AUTHORIZATION own_u;
		CREATE TABLE public.what (w text); ALTER TABLE public.what OWNER TO own_u;
		SET ROLE own_u;
		CREATE FUNCTION public.act() RETURNS void LANGUAGE plpgsql AS $f$
		DECLARE s text; t text; BEGIN
			IF EXISTS (SELECT 1 FROM public.what WHERE w = 'raise') THEN RAISE EXCEPTION 'owner code fails'; END IF;
			IF EXISTS (SELECT 1 FROM public.what WHERE w = 'squat') THEN
				SELECT nspname INTO s FROM pg_namespace WHERE nspname LIKE 'kingres\_step\_%';
				IF s IS NOT NULL THEN
					EXECUTE format('CREATE OR REPLACE FUNCTION %I.f(int) RETURNS int LANGUAGE sql AS ''SELECT 1''', s);
					EXECUTE format('CREATE OR REPLACE VIEW %I.v AS SELECT 1 AS x', s);
					EXECUTE format('DROP OPERATOR IF EXISTS %I.### (int, int); CREATE OPERATOR %I.### (LEFTARG = int, RIGHTARG = int, FUNCTION = int4pl)', s, s);
					EXECUTE format('CREATE OR REPLACE VIEW own_s.uses_step AS SELECT %I.f(1) AS x', s);
				END IF;
			END IF;
			IF EXISTS (SELECT 1 FROM public.what WHERE w = 'swap') THEN
				SELECT n.nspname, c.relname INTO s, t FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
				 WHERE n.nspname LIKE 'kingres\_step\_%' AND c.relkind = 'r';
				IF s IS NOT NULL AND to_regclass(format('%I.taken_away', s)) IS NULL AND to_regclass('own_s.tried') IS NULL THEN
					EXECUTE format('ALTER TABLE %I.%I RENAME TO taken_away', s, t);
					EXECUTE format('CREATE VIEW %I.%I AS SELECT 1 AS x', s, t);
				END IF;
			END IF;
		END $f$;
		CREATE FUNCTION public.p(int) RETURNS boolean IMMUTABLE LANGUAGE plpgsql AS 'BEGIN PERFORM public.act(); RETURN true; END';});
}
$n1->safe_psql('postgres', q{SET ROLE own_u; CREATE TABLE public.t (id int PRIMARY KEY, v int); INSERT INTO public.t SELECT g, g FROM generate_series(1, 100) g});
$n1->safe_psql('postgres', "SELECT kingres.create_distributed_table('public.t', 'id', bucket_count => 4)");
$n1->safe_psql('postgres', 'SET ROLE own_u; CREATE INDEX t_p ON public.t (v) WHERE public.p(1)');
$_->safe_psql('postgres', 'REVOKE CREATE ON SCHEMA public FROM own_u, other_u') for @nodes;
my $col = $n1->safe_psql('postgres', "SELECT colocation_id FROM kingres.dist_table WHERE relid = 'public.t'::regclass");
sub other
{
	my ($b) = @_;
	return $n1->safe_psql('postgres', qq{SELECT (SELECT max(n.group_id) FROM kingres.node n WHERE n.group_id <> m.group_id)
		FROM kingres.bucket_map m WHERE m.colocation_id = $col AND m.bucket = $b});
}
my $state = q{SELECT (SELECT count(*) FROM pg_namespace WHERE nspname LIKE 'kingres\_step%'),
	has_schema_privilege('own_u', 'public', 'CREATE'), has_table_privilege('own_u', 'public.t', 'SELECT'),
	(SELECT count(*) FROM pg_class WHERE relname IN ('taken_away', 'uses_step', 'v') AND relnamespace = 'public'::regnamespace),
	(SELECT count(*) FROM pg_proc WHERE proname = 'f' AND pronamespace = 'public'::regnamespace),
	(SELECT count(*) FROM pg_operator WHERE oprname = '###' AND oprnamespace = 'public'::regnamespace)};
sub state { return join(' ', map { $_->safe_psql('postgres', $state) } @nodes); }
my $clean = state();
sub what { my ($w) = @_; $_->safe_psql('postgres', "TRUNCATE public.what; INSERT INTO public.what VALUES ('$w')") for @nodes; return; }
my $same = q{SELECT current_user, current_setting('search_path'), current_setting('work_mem')};

for my $call ([ 'move', "SELECT kingres.move_bucket($col, 0, " . other(0) . ")" ], [ 'split', "SELECT kingres.split_bucket($col, 1, 2)" ])
{
	my ($kind, $sql) = @$call;
	what('raise');
	my ($out, $err);
	$n1->psql('postgres', "$same; $sql; $same", stdout => \$out, stderr => \$err, on_error_stop => 0);
	like($err, qr/owner code fails/, "$kind: fails with the error of the function");
	my @l = split /\n/, $out;
	is($l[-1], $l[0], "$kind: the session has its user and settings");
	ok($n1->poll_query_until('postgres', "SELECT NOT EXISTS (SELECT 1 FROM kingres.bucket_move WHERE phase NOT IN ('done', 'failed', 'aborted', 'cleaning')) AND NOT EXISTS (SELECT 1 FROM kingres.bucket_split WHERE phase NOT IN ('done', 'failed', 'aborted', 'cleaning'))"), "$kind: nothing stays unfinished");
	is(state(), $clean, "$kind: no schema of the step and no grant stays");
	what('nothing');
	my ($rc, $o, $e) = run_sql($n1, $sql);
	is($rc, 0, "$kind: succeeds once the function no longer fails") or diag($e);
}

for my $w ('squat', 'swap')
{
	what($w);
	my ($rc, $o, $e) = run_sql($n1, "SELECT kingres.move_bucket($col, 2, " . other(2) . ")");
	note("$w: rc=$rc $e");
	ok($rc == 0 || $e =~ /ERROR:  \S/, "$w: succeeds or fails with a message");
	ok($n1->poll_query_until('postgres', "SELECT NOT EXISTS (SELECT 1 FROM kingres.bucket_move WHERE phase NOT IN ('done', 'failed', 'aborted', 'cleaning'))"), "$w: nothing stays unfinished");
	is(state(), $clean, "$w: nothing of it stays");
	is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_class c WHERE c.relname ~ '^t_b[0-9]+$' AND c.relnamespace = 'public'::regnamespace AND c.relkind <> 'r'}) } @nodes), '0 0', "$w: only tables under the names of the partitions");
}
what('nothing');

# the owner of the table changes while a move is between its inspection and the attach
{
	my $file = "$PostgreSQL::Test::Utils::tmp_check/owner_change_$$";
	open(my $fh, '>', $file) or die "$file: $!";
	close($fh);
	my ($mout, $merr) = ('', '');
	my $move = IPC::Run::start([ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres',
		'-c', "SET kingres_shard.fault_injection = 'move_after_subscription:wait:$file'",
		'-c', "SELECT kingres.move_bucket($col, 3, " . other(3) . ")" ], '>', \$mout, '2>', \$merr);
	ok(wait_for_fault_file("$file.reached", 60), 'the move is held');
	my ($rc, $o, $e) = run_sql($n1, "SET lock_timeout = '10s'; ALTER TABLE public.t OWNER TO other_u");
	note("owner change while held: rc=$rc $e");
	unlink($file);
	$move->finish;
	note("move: $mout $merr");
	($rc, $o, $e) = run_sql($n1, 'ALTER TABLE public.t OWNER TO other_u') if $rc != 0;
	ok($n1->poll_query_until('postgres', "SELECT NOT EXISTS (SELECT 1 FROM kingres.bucket_move WHERE phase NOT IN ('done', 'failed', 'aborted', 'cleaning'))"), 'nothing stays unfinished');
	is(join(' ', map { $_->safe_psql('postgres', q{SELECT DISTINCT pg_get_userbyid(relowner) FROM pg_class WHERE relname ~ '^t(_b[0-9]+)?$' AND relnamespace = 'public'::regnamespace}) } @nodes), 'other_u other_u', 'one owner for the table and its partitions on every node');
}
is($n1->safe_psql('postgres', 'SELECT count(*), sum(v) FROM public.t'), '100|5050', 'the rows are as they were');
done_testing();
