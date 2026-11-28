# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/300_extension_registry.pl: the registry of phase 15 (design/extension-management-phase15.md, "Allowlist and registry"): what the
# compiled registry says, KE001 and KE002 at CREATE EXTENSION before any script runs, the escape hatch for an unlisted extension
# (and that it never lets a refused one through), the exemption of the extensions of KingresDB itself and of the sessions of other nodes,
# the record in kingres.extension_registry, the update of a database that already has extensions, and check_cluster for an unmanaged one.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('er', 3);
my ($n1, $n2, $n3) = @nodes;

# --- the registry as the user sees it
my $names = $n1->safe_psql('postgres', q{SELECT string_agg(name, ',' ORDER BY name) FROM kingres.supported_extensions});
like($names, qr/\bplpgsql\b.*\bpg_stat_statements\b|\bpg_stat_statements\b.*\bplpgsql\b/, 'the registry lists plpgsql and pg_stat_statements');
like($names, qr/\bcitus\b/, '... and the refused entries, with a reason');
is($n1->safe_psql('postgres', q{SELECT status FROM kingres.supported_extensions WHERE name = 'citus'}), 'refused', 'citus is refused');
like($n1->safe_psql('postgres', q{SELECT reason FROM kingres.supported_extensions WHERE name = 'timescaledb'}), qr/time partitioning/i,
	'a refused entry says what it duplicates');
is($n1->safe_psql('postgres', q{SELECT overlaps_with FROM kingres.supported_extensions WHERE name = 'timescaledb'}), 'timePartitioning', '... and names the component');
is($n1->safe_psql('postgres', q{SELECT string_agg(name, ',' ORDER BY name) FROM kingres.supported_extensions WHERE name NOT LIKE 'kingres_fx_%' AND status <> 'refused' AND name NOT IN ('plpgsql', 'pg_stat_statements')}),
	'pg_cron,pgaudit,vector', 'the third-party extensions of the registry are the three that the owner approved on 2026-11-25 (pgvector, pg_cron, pgaudit)');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.supported_extensions WHERE name LIKE 'kingres_fx_%'}), '10', 'the fixtures named by the developer setting are in it');

my $header = do { local (@ARGV, $/) = ("$FindBin::RealBin/../src/ext_registry.h"); <> };
my ($rev) = $header =~ /KINGRES_EXT_REGISTRY_REVISION "([0-9a-f]+)"/;
is($n1->safe_psql('postgres', 'SELECT kingres.extension_registry_version()'), $rev, 'the revision of the compiled registry is the one of the generated header');

# --- KE001: not listed
my $err = err_of($n1, 'CREATE EXTENSION pg_trgm');
like($err, qr/ERROR:  KE001: extension "pg_trgm" is not in the list of supported extensions/, 'KE001 for an extension that the registry does not list');
like($err, qr/supported_extensions/, '... with the hint that names the view');
is(ext_at($n1, 'pg_trgm'), '', '... and nothing was created');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_pure VERSION '9.9'});
like($err, qr/ERROR:  KE001: version "9.9" of extension "kingres_fx_pure" is not in the registry/, 'KE001 for a version that is not listed');
like($err, qr/1\.0,1\.1/, '... and the hint lists the versions of this major');
is(ext_at($n1, 'kingres_fx_pure'), '', '... nothing was created');
$err = err_of($n1, q{ALTER EXTENSION kingres_fx_pure UPDATE TO '9.9'});
like($err, qr/ERROR:  (KE001|42704)/, 'an update to a version that is not listed is refused (or the extension is not there)');

# --- KE002: refused, whatever the setting says
$err = err_of($n1, 'CREATE EXTENSION citus');
like($err, qr/ERROR:  KE002: extension "citus" is not supported: /, 'KE002 for a refused extension');
like($err, qr/sharding/, '... with the component it overlaps');
$err = err_of($n1, 'CREATE EXTENSION citus_columnar');
like($err, qr/KE002/, 'KE002 for citus_columnar');
$err = err_of($n1, "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION citus");
like($err, qr/KE002/, 'the escape hatch never lets a refused extension through');
$err = err_of($n1, "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION kingres_fx_refused");
like($err, qr/KE002.*Fixture of the tests/s, '... nor a refused fixture');
$err = err_of($n1, q{CREATE EXTENSION citus_stat_statements});
like($err, qr/KE002/, 'a name that a refused entry also refuses (citus_*) is refused');

# --- the escape hatch
$err = err_of($n2, "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION pg_trgm");
unlike($err // '', qr/ERROR/, 'a superuser with kingres_shard.allow_unlisted_extensions = on makes an unlisted extension');
like($err, qr/WARNING:.*pg_trgm.*unmanaged/s, '... with a warning that says it is unmanaged');
isnt(ext_at($n2, 'pg_trgm'), '', '... on this node');
is(ext_at($n1, 'pg_trgm') . ext_at($n3, 'pg_trgm'), '', '... and on this node only');
like(reg_row($n2, 'pg_trgm'), qr/:unmanaged$/, 'its row says unmanaged');
my $problems = $n1->safe_psql('postgres', q{SELECT coalesce(string_agg(check_name || ':' || node_id, ' ' ORDER BY check_name, node_id), '') FROM kingres.check_cluster()});
is($problems, 'extension_unmanaged:2', 'check_cluster of the map group primary reports the extension that node 2 has on its own');
is($n2->safe_psql('postgres', "SET ROLE NONE; SHOW kingres_shard.allow_unlisted_extensions"), 'off', 'the setting is off by default');
my ($rc, $out, $e2) = run_sql($n2, "CREATE ROLE ks_er_plain LOGIN;\nSET ROLE ks_er_plain;\nSET kingres_shard.allow_unlisted_extensions = on");
like($e2, qr/permission denied/, 'only a superuser can set it');
$n2->safe_psql('postgres', 'DROP EXTENSION pg_trgm');
is(reg_row($n2, 'pg_trgm'), '', 'dropping an unmanaged extension removes its row');

# --- the extensions of KingresDB itself, and plpgsql
$err = err_of($n1, 'CREATE EXTENSION IF NOT EXISTS kingres_columnar');
unlike($err // '', qr/KE00/, 'an extension of KingresDB is not checked against the registry');
is(reg_row($n1, 'kingres_columnar'), '', '... and has no row in the registry of installed extensions');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.extension_registry WHERE name LIKE 'kingres\_%' ESCAPE '\' AND name NOT LIKE 'kingres\_fx\_%' ESCAPE '\'}), '0',
	'no row names an extension of KingresDB');
like(reg_row($n1, 'plpgsql'), qr/^1\.0:managed$/, 'plpgsql, which is listed, was recorded as managed when the extension was updated');

# --- DROP EXTENSION ... CASCADE of a listed extension
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
$err = err_of($n1, 'DROP EXTENSION kingres_fx_pure CASCADE');
like($err, qr/ERROR:  KE008: DROP EXTENSION kingres_fx_pure CASCADE is not allowed/, 'KE008 for DROP EXTENSION ... CASCADE of a managed extension');
isnt(ext_at($n1, 'kingres_fx_pure'), '', '... and the extension is still there');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
is(ext_at($n1, 'kingres_fx_pure') . ext_at($n2, 'kingres_fx_pure') . ext_at($n3, 'kingres_fx_pure'), '', 'switched off everywhere');

# --- the three functions refuse what the statement refuses
$err = err_of($n1, q{SELECT kingres.switch_extension_on('pg_trgm')});
like($err, qr/KE001/, 'switch_extension_on of an unlisted extension is KE001');
$err = err_of($n1, q{SELECT kingres.switch_extension_on('citus')});
like($err, qr/KE002/, 'switch_extension_on of a refused extension is KE002');
$err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_columnar')});
like($err, qr/KE002.*part of KingresDB/s, 'an extension of KingresDB is not managed by it');
$err = err_of($n1, q{SELECT kingres.update_extension('kingres_fx_pure', '1.1')});
like($err, qr/not installed/, 'update_extension of an extension that is not there says so');
$err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_pure', '9.9')});
like($err, qr/ERROR:  KE001: version "9.9" of extension "kingres_fx_pure" is not in the registry/, 'switch_extension_on of a version that is not listed is KE001');
$err = err_of($n1, q{SELECT kingres.update_extension('kingres_fx_pure', '9.9')});
like($err, qr/ERROR:  KE001: version "9.9"/, '... and so is update_extension');

# --- a session of another node is not checked again (the origin has done it): nodes 2 and 3 got the extension without a refusal of their own
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
is(ext_at($n3, 'kingres_fx_pure'), '1.0' . chr(64) . 'kingres_fx_pure', 'the other nodes have what the origin made');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});

done_testing();
