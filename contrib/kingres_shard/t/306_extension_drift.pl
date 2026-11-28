# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/306_extension_drift.pl: operations on a managed extension that left the nodes different without any message (review of phase 15, M4):
# ALTER EXTENSION ... SET SCHEMA and ADD / DROP of a member (this node only), DROP SCHEMA ... CASCADE and DROP OWNED taking the extension
# past the rule that nothing may depend on it, CREATE EXTENSION ... CASCADE making an extension that the registry does not list (or
# refuses), and add_node changing a node that it then refuses because it belongs to another cluster.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql make_node);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row fixtures_conf);

my @nodes = ext_cluster('dr', 3, extra => "shared_preload_libraries = 'kingres_shard,pg_stat_statements'
");
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);

sub everywhere
{
	my ($name) = @_;
	return join(' ', map { ext_at($_, $name) || '-' } @nodes);
}

# --- 1. SET SCHEMA and ADD / DROP of a member of a managed extension: refused, nothing changes on any node
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('pg_stat_statements')});
my $pgss = ext_at($n1, 'pg_stat_statements');
like($pgss, qr/\@public$/, 'pg_stat_statements (relocatable) is made in public');
is(everywhere('pg_stat_statements'), join(' ', ($pgss) x 3), '... on every node');
$n1->safe_psql('postgres', q{CREATE SCHEMA dr_s; CREATE TABLE public.dr_t (id int)});
my $err = err_of($n1, q{ALTER EXTENSION pg_stat_statements SET SCHEMA dr_s});
like($err, qr/ERROR:  0A000: ALTER EXTENSION pg_stat_statements SET SCHEMA is not allowed for an extension that KingresDB manages/, 'SET SCHEMA of a managed extension is refused');
like($err, qr/HINT:  Drop the extension and make it again/, '... with the way out');
is(everywhere('pg_stat_statements'), join(' ', ($pgss) x 3), '... and no node has another schema');
like(err_of($n1, q{ALTER EXTENSION pg_stat_statements ADD TABLE public.dr_t}), qr/ERROR:  0A000: ALTER EXTENSION pg_stat_statements ADD is not allowed/, 'ADD of a member is refused');
like(err_of($n1, q{ALTER EXTENSION pg_stat_statements DROP VIEW pg_stat_statements_info}), qr/ERROR:  0A000: ALTER EXTENSION pg_stat_statements DROP is not allowed/, 'DROP of a member is refused');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM pg_depend d WHERE d.deptype = 'e' AND d.refobjid = (SELECT oid FROM pg_extension WHERE extname = 'pg_stat_statements') AND d.objid = 'public.dr_t'::regclass}), '0', '... the table is not a member');
# an extension that the registry does not list is node-local and may be changed here
$n2->safe_psql('postgres', "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION pg_trgm");
$n2->safe_psql('postgres', q{CREATE SCHEMA dr_s; ALTER EXTENSION pg_trgm SET SCHEMA dr_s});
like(ext_at($n2, 'pg_trgm'), qr/\@dr_s$/, 'an unmanaged extension may be moved on its node');
$n2->safe_psql('postgres', q{DROP EXTENSION pg_trgm; DROP SCHEMA dr_s});
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('pg_stat_statements'); DROP TABLE public.dr_t});

# --- 2. DROP SCHEMA ... CASCADE and DROP OWNED take a managed extension: refused, the extension and its dependents stay on every node
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('pg_stat_statements', NULL, 'dr_s')});
my $pgss_s = ext_at($n1, 'pg_stat_statements');
like($pgss_s, qr/\@dr_s$/, 'in a schema of its own');
is(everywhere('pg_stat_statements'), join(' ', ($pgss_s) x 3), '... on every node');
$err = err_of($n1, q{DROP SCHEMA dr_s CASCADE});
like($err, qr/ERROR:  KE008: extension "pg_stat_statements" is managed by KingresDB and cannot be dropped by DROP SCHEMA/, 'DROP SCHEMA ... CASCADE of the schema of a managed extension is refused (KE008)');
is(everywhere('pg_stat_statements'), join(' ', ($pgss_s) x 3), '... and the extension is still there on every node');
$n1->safe_psql('postgres', q{CREATE SCHEMA dr_other; CREATE TABLE dr_other.t (id int)});
unlike(err_of($n1, q{DROP SCHEMA dr_other CASCADE}), qr/ERROR/, 'a schema without a managed extension is dropped as before');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('pg_stat_statements'); DROP SCHEMA dr_s CASCADE});
for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE dr_maker LOGIN; GRANT CREATE ON DATABASE postgres TO dr_maker}); }
$err = err_of($n1, q{SET ROLE dr_maker; SELECT kingres.switch_extension_on('kingres_fx_pure')});
is($err, '', 'a role makes a trusted extension');
$err = err_of($n1, q{DROP OWNED BY dr_maker});
like($err, qr/ERROR:  KE008: extension "kingres_fx_pure" is managed by KingresDB and cannot be dropped by DROP OWNED/, 'DROP OWNED BY the owner of a managed extension is refused (KE008)');
is(everywhere('kingres_fx_pure'), join(' ', ("1.0${AT}kingres_fx_pure") x 3), '... and the extension is still there on every node');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
is(err_of($n1, q{DROP OWNED BY dr_maker}), '', 'with the extension gone it goes through');

# --- 3. CREATE EXTENSION ... CASCADE makes what the registry does not list, or refuses
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_cascade CASCADE});
like($err, qr/ERROR:  KE001: extension "pg_trgm" is not in the list of supported extensions/, 'a CASCADE that would make an unlisted extension is KE001');
is(ext_at($n1, 'pg_trgm') . ext_at($n1, 'kingres_fx_cascade'), '', '... and neither was made (the statement rolled back)');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_cascade2 CASCADE});
like($err, qr/ERROR:  KE002: extension "kingres_fx_refused" is not supported: Fixture of the tests/, 'a CASCADE that would make a refused extension is KE002, not KE001');
is(ext_at($n1, 'kingres_fx_refused') . ext_at($n1, 'kingres_fx_cascade2'), '', '... and neither was made');
# one that is installed (the escape hatch, or there before the registry) is still updated on its node
$n1->safe_psql('postgres', "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION pg_trgm");
unlike(err_of($n1, q{ALTER EXTENSION pg_trgm UPDATE}), qr/ERROR/, 'ALTER EXTENSION UPDATE of an unmanaged extension that is installed is not refused');
$n1->safe_psql('postgres', q{DROP EXTENSION pg_trgm});

# --- 4. add_node: a node that belongs to another cluster is refused before it is changed
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
my $n4 = make_node('dr4', extra => fixtures_conf());
$n4->safe_psql('postgres', q{CREATE EXTENSION kingres_shard});
$n4->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n4->host, $n4->port));
# a node whose secret is gone accepts the session of a superuser (that is how it can be repaired), so add_node meets it and has to refuse it
$n4->safe_psql('postgres', q{DELETE FROM kingres.cluster_secret});
$err = err_of($n1, sprintf("SELECT kingres.add_node('%s', %d)", $n4->host, $n4->port));
like($err, qr/ERROR:  .*already belongs to a cluster/, 'add_node of a node of another cluster is refused');
is(ext_at($n4, 'kingres_fx_pure'), '', '... and the managed extension was not made on it');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.node}), '3', '... nor was it registered');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});

done_testing();
