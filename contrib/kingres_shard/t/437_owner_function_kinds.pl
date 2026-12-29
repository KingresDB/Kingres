# Every kind of function of a role that is not a superuser gives the same answer whether the extension works in the session or not, and in the
# session where it works it runs as its owner.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time);
use KingresShardTest qw(make_node run_sql);

my $n = make_node('ofk');
$n->safe_psql('postgres', 'CREATE EXTENSION kingres_shard; CREATE ROLE own_u; GRANT CREATE ON SCHEMA public TO own_u');
# the check: where the extension works, only the owner runs the function
my $chk = q{IF current_setting(''kingres_shard.forwarded'') = ''on'' AND current_user <> ''own_u'' THEN RAISE EXCEPTION ''ran as %'', current_user; END IF;};
my $sql = qq{SET ROLE own_u;
CREATE FUNCTION public.srf_sql(int) RETURNS SETOF int LANGUAGE sql AS 'SELECT g FROM generate_series(1, \$1) g';
CREATE FUNCTION public.srf_mat(int) RETURNS SETOF int LANGUAGE plpgsql AS 'BEGIN $chk FOR i IN 1..\$1 LOOP RETURN NEXT i * 2; END LOOP; END';
CREATE FUNCTION public.poly(anyelement) RETURNS text LANGUAGE plpgsql AS 'BEGIN $chk RETURN pg_typeof(\$1)::text || '':'' || \$1::text; END';
CREATE FUNCTION public.vari(VARIADIC anyarray) RETURNS text LANGUAGE plpgsql AS 'BEGIN $chk RETURN pg_typeof(\$1)::text || '':'' || array_length(\$1, 1); END';
CREATE FUNCTION public.strict_f(int, int) RETURNS int STRICT LANGUAGE plpgsql AS 'BEGIN $chk RETURN \$1 + \$2; END';
CREATE FUNCTION public.sqlf(int) RETURNS int LANGUAGE sql AS 'SELECT \$1 * 3';
CREATE FUNCTION public.rec(int) RETURNS int LANGUAGE plpgsql AS 'BEGIN $chk IF \$1 <= 0 THEN RETURN 0; END IF; RETURN public.rec(\$1 - 1) + 1; END';
CREATE FUNCTION public.boom(int) RETURNS int LANGUAGE plpgsql AS 'BEGIN $chk IF \$1 % 3 = 0 THEN RAISE EXCEPTION ''no''; END IF; RETURN \$1; END';
CREATE FUNCTION public.caught(int) RETURNS int LANGUAGE plpgsql AS 'BEGIN $chk BEGIN RETURN public.boom(\$1); EXCEPTION WHEN raise_exception THEN RETURN -1; END; END';
CREATE FUNCTION public.sfn(int, int) RETURNS int LANGUAGE plpgsql AS 'BEGIN $chk RETURN coalesce(\$1, 0) + \$2; END';
CREATE FUNCTION public.ffn(int) RETURNS text LANGUAGE plpgsql AS 'BEGIN $chk RETURN ''total '' || \$1; END';
CREATE AGGREGATE public.agg(int) (SFUNC = public.sfn, STYPE = int, FINALFUNC = public.ffn);
CREATE TABLE public.trg (a int, b int);
CREATE FUNCTION public.tfn() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN $chk NEW.b := NEW.a * 10; RETURN NEW; END';
CREATE TRIGGER t BEFORE INSERT ON public.trg FOR EACH ROW EXECUTE FUNCTION public.tfn();
CREATE FUNCTION public.cheap(int) RETURNS int IMMUTABLE LANGUAGE plpgsql AS 'BEGIN RETURN \$1; END';};
$n->safe_psql('postgres', $sql);

my %queries = (
	'set-returning, value per call' => 'SELECT public.srf_sql(3), public.srf_sql(2)',
	'set-returning, materialized' => 'SELECT * FROM public.srf_mat(4)',
	'polymorphic' => q{SELECT public.poly(1), public.poly('x'::text), public.poly(1.5)},
	'variadic' => q{SELECT public.vari(1, 2, 3), public.vari(VARIADIC ARRAY['a', 'b'])},
	'strict with NULL' => 'SELECT public.strict_f(1, NULL) IS NULL, public.strict_f(1, 2), public.strict_f(NULL, g) FROM generate_series(1, 2) g',
	'trigger' => 'TRUNCATE public.trg; INSERT INTO public.trg (a) SELECT generate_series(1, 3); SELECT * FROM public.trg ORDER BY a',
	'aggregate' => 'SELECT public.agg(g) FROM generate_series(1, 100) g',
	'window' => 'SELECT public.agg(g) OVER (ORDER BY g ROWS 2 PRECEDING) FROM generate_series(1, 6) g',
	'SQL function' => 'SELECT public.sqlf(g) FROM generate_series(1, 3) g',
	'recursion' => 'SELECT public.rec(50), public.rec(public.rec(public.rec(3)))',
	'caught errors, then more calls' => 'SELECT public.caught(g), public.strict_f(g, 1) FROM generate_series(1, 10) g',
);
my $on = "-c kingres_shard.forwarded=on";
for my $name (sort keys %queries)
{
	my $plain = $n->safe_psql('postgres', $queries{$name});
	local $ENV{PGOPTIONS} = $on;
	my ($rc, $out, $err) = run_sql($n, $queries{$name});
	is("$rc $out", "0 $plain", "$name: the same answer");
}

# many calls in one statement: the time and the memory of the backend
my $many = 'SELECT sum(public.cheap(g)) FROM generate_series(1, 300000) g';
my $mem = 'SELECT sum(total_bytes) FROM pg_backend_memory_contexts';
my %took;
my %grew;
for my $mode ('plain', 'working')
{
	local $ENV{PGOPTIONS} = $mode eq 'working' ? $on : '';
	my $start = time();
	my $out = $n->safe_psql('postgres', "$mem; $many; $mem");
	$took{$mode} = time() - $start;
	my @l = split /\n/, $out;
	is($l[1], '45000150000', "300000 calls, $mode: the sum");
	$grew{$mode} = $l[2] - $l[0];
}
note(sprintf('300000 calls: %.3f s plain, %.3f s while the extension works (%.2f us per call more); memory grew %d and %d bytes',
	$took{plain}, $took{working}, ($took{working} - $took{plain}) * 1e6 / 300000, $grew{plain}, $grew{working}));
cmp_ok($grew{working} - $grew{plain}, '<', 1_000_000, 'the calls keep no memory');
done_testing();
