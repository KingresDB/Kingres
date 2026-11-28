# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/321_extension_hardening.pl: the fixes of the review of the rest of phase 15 (p15-rest, 77fc061421).
#
#   A. H1: a registry that a role that is not a superuser planted (a table of that name with other column types, or with the right ones, in a database that
#      has no schema kingres) is not trusted: no crash, no lock
#   B. M1: the guard of an entry point of another extension takes the shared feature lock, so the switch-on of an extension that needs columnar free
#      waits for a transaction that makes a columnar table and then refuses (KE006)
#   C. M2: a schema that a role other than the installer owns is refused even when its CREATE is revoked; a schema fixed by the control file is looked at by
#      the event trigger (KE005, nothing made)
#   D. M3: KE004 when another node lacks the library
#   E. M4: a standby is not refused for a library of its primary that no managed extension needs; it is for a library of KingresDB
#   F. M5: the partman probe: a table that a role that is not a superuser made is no registry; a caller that cannot read a real one is refused (fail closed)
#   G. L3: internal_file_digest is for superusers

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(sleep);
use KingresShardTest qw(make_node run_sql start_psql finish_psql make_standby register_standby);
use KingresExtTest qw(ext_cluster err_of);

# ---- A. a planted registry
{
	my $n = make_node('hh');
	$n->safe_psql('postgres', q{CREATE EXTENSION kingres_sketch; CREATE ROLE evil LOGIN; GRANT CREATE ON DATABASE postgres TO evil;});
	is($n->safe_psql('postgres', q{SELECT count(*) FROM pg_namespace WHERE nspname = 'kingres'}), '0', 'A: the database has no schema kingres');
	for my $plant (
		[ 'a table with other column types', q{CREATE TABLE kingres.extension_registry (name int8, version int8, schema_name int8, state int8, locks bytea, lock_reason int8)} ],
		[ 'a table with the right types and a lock', q{CREATE TABLE kingres.extension_registry (name name, version text, schema_name name, state text, locks text[], lock_reason text);
			INSERT INTO kingres.extension_registry VALUES ('kfx_planted', '1', 'public', 'managed', '{sketch,columnar,ledger,pushdown}', 'planted')} ],
		[ 'a view', q{CREATE VIEW kingres.extension_registry AS SELECT 'x'::name AS name, 'x'::text AS version, 'x'::name AS schema_name, 'managed'::text AS state, '{sketch}'::text[] AS locks, 'planted'::text AS lock_reason} ],
		[ 'a table with fewer columns', q{CREATE TABLE kingres.extension_registry (name name, version text)} ],
	  )
	{
		my ($label, $sql) = @$plant;
		my ($rc, $out, $err) = run_sql($n, "CREATE SCHEMA kingres;\n$sql", extra_params => [ '-U', 'evil' ]);
		is($rc, 0, "A: the plant is made by a role that is not a superuser ($label)") or diag($err);
		($rc, $out, $err) = run_sql($n, q{SELECT kingres_sketch.hll_cardinality(kingres_sketch.hll_add_agg(g)) > 0 FROM generate_series(1, 10) g});
		is($rc, 0, "A: a sketch aggregate runs, the backend did not crash ($label)") or diag($err);
		unlike($err, qr/KE007|server closed|terminated/, "A: ... and no lock took effect ($label)");
		($rc, $out, $err) = run_sql($n, q{SELECT kingres_sketch.hll_empty()});
		is($rc, 0, "A: hll_empty works ($label)") or diag($err);
		run_sql($n, q{DROP SCHEMA kingres CASCADE});
	}
	$n->stop;
}

my @nodes = ext_cluster('hd', 2, extra => "shared_preload_libraries = 'kingres_shard,kingres_columnar'\n");
my ($n1, $n2) = @nodes;
sub q1 { my ($n, $sql) = @_; return $n->safe_psql('postgres', $sql); }
$_->safe_psql('postgres', 'CREATE EXTENSION kingres_columnar') for @nodes;

# ---- B. the shared lock
{
	my $a = start_psql($n1, q{BEGIN; CREATE TABLE public.r1 (i int) USING columnar; SELECT pg_sleep(3); COMMIT});
	sleep(1.0);
	my $err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lockcol')});
	my ($ao, $ae) = finish_psql($a);
	like($err, qr/KE006.*columnar/s, 'B: the switch-on that needs columnar free waited for the transaction that makes a columnar table and then refused it (KE006)') or diag($err . $ae);
	is(q1($n1, q{SELECT count(*) FROM pg_extension WHERE extname = 'kingres_fx_lockcol'}), '0', 'B: the extension was not made');
	q1($n1, q{DROP TABLE public.r1});
	# the other direction: the extension is switched on first, the creation waits and then fails with KE007
	q1($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lockcol')});
	like(err_of($n1, q{CREATE TABLE public.r2 (i int) USING columnar}), qr/KE007/, 'B: with the lock on, a columnar table is refused (KE007)');
	q1($n1, q{SELECT kingres.switch_extension_off('kingres_fx_lockcol')});
}

# ---- C. the schema rule
q1($n1, q{
	CREATE ROLE kfx_dev;
	CREATE SCHEMA kfx_owned AUTHORIZATION kfx_dev;
	REVOKE CREATE ON SCHEMA kfx_owned FROM PUBLIC;
	REVOKE CREATE ON SCHEMA kfx_owned FROM kfx_dev;
});
my $err = err_of($n1, q{CREATE EXTENSION kingres_fx_catch SCHEMA kfx_owned});
like($err, qr/KE005.*kfx_dev owns it/s, 'C: a schema that another role owns is refused even when its CREATE is revoked') or diag($err);
q1($n1, q{CREATE SCHEMA kingres_fx_pure AUTHORIZATION kfx_dev});
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/KE005.*kingres_fx_pure.*kfx_dev owns it/s, 'C: the schema that the control file fixes is looked at too (the event trigger)') or diag($err);
is(join('', map { q1($_, q{SELECT count(*) FROM pg_extension WHERE extname = 'kingres_fx_pure'}) } @nodes), '00', 'C: nothing was made');
q1($n1, q{DROP SCHEMA kingres_fx_pure});

# ---- D. every node is asked for the library
{
	$n2->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_shard'\n");
	$n2->restart;
	$err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_hook')});
	like($err, qr/KE004.*library "kingres_columnar".*node 2 has not loaded it/s, 'D: KE004 when another node lacks the library') or diag($err);
	is(join('', map { q1($_, q{SELECT count(*) FROM pg_extension WHERE extname = 'kingres_fx_hook'}) } @nodes), '00', 'D: nothing was made on any node');
	$n2->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_shard,kingres_columnar'\n");
	$n2->restart;
	q1($n1, q{SELECT kingres.switch_extension_on('kingres_fx_hook')});
	is(join('', map { q1($_, q{SELECT count(*) FROM pg_extension WHERE extname = 'kingres_fx_hook'}) } @nodes), '11', 'D: made when every node has it');
	q1($n1, q{SELECT kingres.switch_extension_off('kingres_fx_hook')});
}

# ---- F. the partman probe
q1($n1, q{
	CREATE ROLE kfx_user LOGIN;
	CREATE SCHEMA partman AUTHORIZATION kfx_user;
	CREATE TABLE partman.part_config (parent_table text PRIMARY KEY);
	ALTER TABLE partman.part_config OWNER TO kfx_user;
	CREATE TABLE public.f_t (id int PRIMARY KEY);
	INSERT INTO partman.part_config VALUES ('public.f_t');
});
is(q1($n1, q{SELECT count(*) FROM kingres.internal_extension_rule_blockers('distribute', 'public.f_t', '{"column": "id"}') WHERE code = 'partman_parent'}), '0',
	'F: a table of that name that a role that is not a superuser made is no registry of a pg_partman set');
q1($n1, q{
	DROP SCHEMA partman CASCADE;
	CREATE SCHEMA partman;
	CREATE TABLE partman.part_config (parent_table text PRIMARY KEY);
	INSERT INTO partman.part_config VALUES ('public.f_t');
	GRANT EXECUTE ON FUNCTION kingres.internal_extension_rule_blockers(text, regclass, jsonb) TO kfx_user;
	GRANT USAGE ON SCHEMA kingres TO kfx_user;
});
is(q1($n1, q{SELECT count(*) FROM kingres.internal_extension_rule_blockers('distribute', 'public.f_t', '{"column": "id"}') WHERE code = 'partman_parent'}), '1', 'F: a superuser table is the registry: the parent is refused');
my ($rc, $out, $perr) = run_sql($n1, q{SELECT code, detail FROM kingres.internal_extension_rule_blockers('distribute', 'public.f_t', '{"column": "id"}') WHERE code = 'partman_parent'}, extra_params => [ '-U', 'kfx_user' ]);
like($out, qr/partman_parent\|.*it cannot be told whether the table is the parent of a pg_partman set/s, 'F: a caller that cannot read the registry is refused, not let through') or diag($perr . $out);
q1($n1, q{DROP SCHEMA partman CASCADE; DROP TABLE public.f_t});

# ---- G. the digest of a file is for superusers
($rc, $out, $perr) = run_sql($n1, q{SELECT kingres.internal_file_digest('kingres_shard')}, extra_params => [ '-U', 'kfx_user' ]);
like($perr, qr/permission denied/, 'G: a role that is not a superuser cannot ask for the digest of a file');
is(q1($n1, q{SELECT kingres.internal_file_digest('kingres_shard.so.old') IS NULL}), 't', 'G: a name that only contains the suffix is not read as a library');

# ---- E. standby and the libraries of the primary
{
	my @sn = ext_cluster('hs', 2, replication => 1, extra => "shared_preload_libraries = 'kingres_shard,pg_stat_statements'\n");
	my $sb = make_standby($sn[1], 'hs_s2');
	$sb->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_shard'\n");
	$sb->restart;
	my $id = register_standby($sn[0], $sb, 1);
	like($id, qr/^\d+$/, 'E: a standby that lacks a library of its primary that no managed extension needs is registered (as before phase 15)');
	my $sb2 = make_standby($sn[1], 'hs_s2b');
	$sb2->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_shard,\"\$libdir/pg_stat_statements\"'\n");
	$sb2->restart;
	like(register_standby($sn[0], $sb2, 1), qr/^\d+$/, 'E: the spelling of a library does not matter');
}

done_testing();
