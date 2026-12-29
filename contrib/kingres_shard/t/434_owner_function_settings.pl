# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/434_owner_function_settings.pl: what a function of a table owner sets ends with its call when the extension makes the call (issue 124), with or without a SET
# clause and SECURITY DEFINER, and it runs under SECURITY_RESTRICTED_OPERATION; also in a plan that could use parallel workers, and for the check of a domain
# that reads the key after which a chunk of a copy starts.
use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster run_sql);

my @nodes = make_cluster('set', 1);
my ($n1) = @nodes;

# the tables are filled before the functions that the tests put on them are made
$n1->safe_psql('postgres', q{
	CREATE ROLE own_u LOGIN;
	GRANT CREATE ON SCHEMA public TO own_u;
	SET ROLE own_u;
	CREATE TABLE public.d (id int PRIMARY KEY, b int);
	INSERT INTO public.d SELECT x, x FROM generate_series(1, 20) x;
});

# the cast of the row type of a table to text is the owner's to make, and the extension reads rows as text when it compares copies
sub cast_function
{
	my ($attributes) = @_;
	$n1->safe_psql('postgres', qq{
		SET ROLE own_u;
		DROP CAST IF EXISTS (public.d AS text);
		DROP FUNCTION IF EXISTS public.d_text(public.d);
		CREATE FUNCTION public.d_text(public.d) RETURNS text LANGUAGE plpgsql VOLATILE $attributes AS
		\$f\$
		DECLARE restricted boolean := false;
		BEGIN
			BEGIN
				CREATE TEMP TABLE probe (x int) ON COMMIT DROP;
				DROP TABLE probe;
			EXCEPTION WHEN insufficient_privilege THEN
				restricted := true;
			END;
			IF current_user <> 'own_u' OR NOT restricted THEN
				RAISE EXCEPTION 'run as % with restricted = %', current_user, restricted;
			END IF;
			PERFORM pg_catalog.set_config('leak.session', 'yes', false);
			RETURN \$1.id::text;
		END
		\$f\$;
		CREATE CAST (public.d AS text) WITH FUNCTION public.d_text(public.d);
	});
	return;
}

my $after = q{SELECT coalesce(nullif(current_setting('leak.session', true), ''), 'unset') || ' ' || current_setting('work_mem')};
my $work_mem = $n1->safe_psql('postgres', 'SHOW work_mem');

for my $attributes ('', "SET work_mem = '1MB'", 'SECURITY DEFINER', "SECURITY DEFINER SET work_mem = '1MB'")
{
	my $label = $attributes eq '' ? 'a plain function' : $attributes;
	cast_function($attributes);
	my ($rc, $out, $err) = run_sql($n1, "SELECT kingres.internal_reference_digest('public.d') LIKE '20:%';\n$after;");
	is($rc, 0, "$label: called as its owner, restricted") or diag($err);
	is($out, "t\nunset $work_mem", "$label: what it set ended with the call");
}

# a plan that is allowed to use a worker must not take the call there
$n1->safe_psql('postgres', q{
	SET ROLE own_u;
	DROP CAST (public.d AS text);
	DROP FUNCTION public.d_text(public.d);
	CREATE FUNCTION public.d_text(public.d) RETURNS text LANGUAGE plpgsql IMMUTABLE PARALLEL SAFE AS
	$f$ BEGIN IF current_user <> 'own_u' THEN RAISE EXCEPTION 'run as %', current_user; END IF; RETURN $1.id::text; END $f$;
	CREATE CAST (public.d AS text) WITH FUNCTION public.d_text(public.d);
});
my $parallel = (($n1->safe_psql('postgres', 'SHOW server_version_num') >= 160000) ? 'debug_parallel_query' : 'force_parallel_mode');
my ($rc, $out, $err) = run_sql($n1, "SET $parallel = on;\nSELECT kingres.internal_reference_digest('public.d') LIKE '20:%';");
is($rc, 0, 'with parallel plans forced') or diag($err);

# the check of the domain of a key column, run to read the key after which a chunk starts
$n1->safe_psql('postgres', q{
	SET ROLE own_u;
	CREATE DOMAIN public.dom AS int;
	CREATE TABLE public.k (id public.dom PRIMARY KEY, b int);
	INSERT INTO public.k SELECT x, x FROM generate_series(1, 20) x;
	CREATE TABLE public.kcopy (id int PRIMARY KEY, b int);
	CREATE FUNCTION public.dom_check(int) RETURNS boolean IMMUTABLE LANGUAGE plpgsql AS
	$f$ BEGIN
		IF current_user <> 'own_u' THEN RAISE EXCEPTION 'run as %', current_user; END IF;
		PERFORM pg_catalog.set_config('leak.session', 'yes', false);
		RETURN true;
	END $f$;
	ALTER DOMAIN public.dom ADD CHECK (public.dom_check(VALUE));
});
($rc, $out, $err) = run_sql($n1, "SELECT kingres.internal_copy_chunk('public.k', 'public', 'kcopy', 'one_node', NULL, NULL, 1, ARRAY['id'], ARRAY['5'], 100, NULL, false) ->> 'read';\n$after;");
is($rc, 0, 'a chunk after a key of a domain') or diag($err);
is($out, "15\nunset $work_mem", 'what the check set ended with it');

done_testing();
