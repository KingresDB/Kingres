# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/317_extension_table_rules.pl: the table-level rules of the compatibility classes (design/extension-management-phase15.md, "Compatibility classes",
# increment 3): what create_distributed_table and create_reference_table refuse (KE005) when a table uses an extension in a way its class does not allow,
# and what they allow; the rows of table_change_report; the settings that the registry forwards to the remote session; the schema rule of CREATE EXTENSION.
#
#   A. the distribution column of a type of an extension: marked in the registry (allowed) or not (KE005); a column of an unmarked type that is not the key
#   B. the access method of an index: listed for tables (allowed), not listed (KE005), unique through it (KE005, for distribute and for reference)
#   C. an extension that is installed on one node only (per-node): its column type, its default and its access method are refused
#   D. a table access method other than heap and columnar; the parent of a pg_partman set; a table that is not touched stays allowed
#   E. several problems at once (the count and the list), the report that the console reads, a table that is distributed already
#   F. forwardedSettings: the setting of the local session is applied on the remote transaction (SET LOCAL), again when it changes, and not when it is not set
#   G. CREATE EXTENSION ... SCHEMA s is refused when a role other than the installer and the superusers can create objects in s

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of);

my @nodes = ext_cluster('tr', 2, extra => "log_statement = 'all'\n");
my ($n1, $n2) = @nodes;

sub q1 { my ($sql) = @_; return $n1->safe_psql('postgres', $sql); }
sub dist { my ($rel, $col) = @_; return err_of($n1, "SELECT kingres.create_distributed_table('$rel', '$col', bucket_count => 4)"); }
sub reference { my ($rel) = @_; return err_of($n1, "SELECT kingres.create_reference_table('$rel')"); }

q1(q{SELECT kingres.switch_extension_on('kingres_fx_am'); SELECT kingres.switch_extension_on('kingres_fx_node');});
is(q1(q{SELECT string_agg(name || ':' || state, ',' ORDER BY name) FROM kingres.extension_registry WHERE name LIKE 'kingres_fx_%'}),
	'kingres_fx_am:managed,kingres_fx_node:managed', 'the two fixtures are on every node, managed');

# the registry data of the fixtures is in the compiled registry
is(q1(q{SELECT kingres.internal_registry_entry('kingres_fx_am') #>> '{accessMethods,0}'}), 'kingres_fx_btree', 'the registry has the access methods of the entry');
is(q1(q{SELECT kingres.internal_registry_entry('kingres_fx_am') #>> '{distributionKeys,0}'}), 'kingres_fx_mood', '... and its distribution key types');
is(q1(q{SELECT kingres.internal_registry_entry('kingres_fx_am') #>> '{forwardedSettings,0}'}), 'kingres_fx.knob', '... and its forwarded settings');

# ---- A. the distribution column
q1(q{
	CREATE TABLE public.a_key (m kingres_fx_am.kingres_fx_mood PRIMARY KEY, v int);
	CREATE TABLE public.a_bad (o kingres_fx_am.kingres_fx_other PRIMARY KEY, v int);
	CREATE TABLE public.a_free (id int PRIMARY KEY, o kingres_fx_am.kingres_fx_other, arr kingres_fx_am.kingres_fx_other[]);
});
my $err = dist('public.a_bad', 'o');
like($err, qr/KE005/, 'A: a distribution column of a type of an extension that the registry does not mark is refused with KE005');
like($err, qr/distribution column "o" has the type "kingres_fx_other" of extension "kingres_fx_am", which the registry does not mark as a distribution key/, 'A: ... and the message names the column, the type and the extension');
is(q1(q{SELECT count(*) FROM kingres.dist_table WHERE relid = 'public.a_bad'::regclass}), '0', 'A: nothing was changed');
$err = dist('public.a_key', 'm');
unlike($err, qr/KE005/, 'A: a type that the registry marks is not refused by the extension rules');
is(q1(q{SELECT count(*) FROM kingres.dist_table WHERE relid = 'public.a_key'::regclass}), '1', 'A: ... and the table is distributed');
$err = dist('public.a_free', 'id');
is($err, '', 'A: a column of an unmarked type that is not the key, and an array of it, are allowed');
is(q1(q{SELECT count(*) FROM kingres.dist_table WHERE relid = 'public.a_free'::regclass}), '1', 'A: ... and the table is distributed');
q1(q{CREATE TABLE public.a_ref (id int PRIMARY KEY, o kingres_fx_am.kingres_fx_other)});
is(reference('public.a_ref'), '', 'A: a reference table has no distribution column: any type of an everywhere extension is allowed');

# ---- B. the access method of an index
q1(q{
	CREATE TABLE public.b_ok (id int PRIMARY KEY, v int);
	CREATE INDEX b_ok_v ON public.b_ok USING kingres_fx_btree (v);
	CREATE TABLE public.b_unlisted (id int PRIMARY KEY, v int);
	CREATE INDEX b_unl_v ON public.b_unlisted USING kingres_fx_unlisted (v);
	CREATE TABLE public.b_unique (id int PRIMARY KEY, v int);
	CREATE UNIQUE INDEX b_unique_id ON public.b_unique USING kingres_fx_btree (id);
	CREATE TABLE public.b_ref_unique (id int, v int);
	CREATE UNIQUE INDEX b_ref_unique_v ON public.b_ref_unique USING kingres_fx_btree (v);
});
is(dist('public.b_ok', 'id'), '', 'B: an index through an access method that the registry lists is allowed');
is(q1(q{SELECT count(*) FROM kingres.dist_table WHERE relid = 'public.b_ok'::regclass}), '1', 'B: ... and the table is distributed');
cmp_ok($n2->safe_psql('postgres', q{SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am a ON a.oid = c.relam WHERE a.amname = 'kingres_fx_btree'}), '>', 0, 'B: ... and the index is on the buckets of the other node');
$err = dist('public.b_unlisted', 'id');
like($err, qr/KE005.*access method "kingres_fx_unlisted" of extension "kingres_fx_am", which the registry does not list/s, 'B: an access method that the registry does not list for tables is refused with KE005');
$err = dist('public.b_unique', 'id');
like($err, qr/KE005.*the unique index "b_unique_id" goes through the access method "kingres_fx_btree"/s, 'B: a unique index through the access method of an extension is refused with KE005');
$err = reference('public.b_ref_unique');
like($err, qr/KE005.*the unique index "b_ref_unique_v" goes through the access method "kingres_fx_btree"/s, 'B: ... and for a reference table');
is(q1(q{SELECT count(*) FROM kingres.dist_table WHERE relid IN ('public.b_unlisted'::regclass, 'public.b_unique'::regclass, 'public.b_ref_unique'::regclass)}), '0', 'B: nothing was changed');

# ---- C. an extension on one node only
q1(q{
	CREATE TABLE public.c_type (id int PRIMARY KEY, c kingres_fx_node.color);
	CREATE TABLE public.c_default (id int PRIMARY KEY, stamped int DEFAULT kingres_fx_node.stamp());
	CREATE TABLE public.c_index (id int PRIMARY KEY, v int);
	CREATE INDEX c_index_v ON public.c_index USING kingres_fx_node_am (v);
	CREATE TABLE public.c_ref (id int PRIMARY KEY, c kingres_fx_node.color);
});
$err = dist('public.c_type', 'id');
like($err, qr/KE005.*column "c" has the type "color" of extension "kingres_fx_node", which is installed on one node only \(placement perNode\)/s, 'C: a column type of a per-node extension is refused with KE005');
$err = dist('public.c_default', 'id');
like($err, qr/KE005.*the default of column "stamped" calls a function of extension "kingres_fx_node"/s, 'C: a default that calls a function of a per-node extension is refused');
$err = dist('public.c_index', 'id');
like($err, qr/KE005.*the index "c_index_v" uses the access method "kingres_fx_node_am" of extension "kingres_fx_node", which is installed on one node only/s, 'C: an access method of a per-node extension is refused');
$err = reference('public.c_ref');
like($err, qr/KE005.*column "c" has the type "color"/s, 'C: ... and for a reference table');

# ---- D. the table access method, the partman parent, a table that no extension touches
q1(q{
	CREATE ACCESS METHOD kfx_heap2 TYPE TABLE HANDLER heap_tableam_handler;
	CREATE TABLE public.d_am (id int PRIMARY KEY, v int) USING kfx_heap2;
	CREATE SCHEMA partman;
	CREATE TABLE partman.part_config (parent_table text PRIMARY KEY);
	CREATE TABLE public.d_pm (id int PRIMARY KEY, v int);
	INSERT INTO partman.part_config VALUES ('public.d_pm');
	CREATE TABLE public.d_plain (id int PRIMARY KEY, v text);
});
$err = dist('public.d_am', 'id');
like($err, qr/KE005.*the table access method "kfx_heap2" of "public.d_am" is not supported on distributed and reference tables/s, 'D: a table access method other than heap and columnar is refused with KE005');
$err = reference('public.d_am');
like($err, qr/KE005.*table access method "kfx_heap2"/s, 'D: ... and for a reference table');
$err = dist('public.d_pm', 'id');
like($err, qr/KE005.*the table is the parent of a pg_partman set/s, 'D: the parent of a pg_partman set is refused with KE005');
$err = reference('public.d_pm');
like($err, qr/KE005.*parent of a pg_partman set/s, 'D: ... and for a reference table');
is(dist('public.d_plain', 'id'), '', 'D: a table that no extension touches is distributed as before');

# ---- E. several problems, the report, a table that is distributed already
q1(q{
	CREATE TABLE public.e_many (o kingres_fx_am.kingres_fx_other PRIMARY KEY, c kingres_fx_node.color, v int);
	CREATE INDEX e_many_v ON public.e_many USING kingres_fx_unlisted (v);
});
$err = dist('public.e_many', 'o');
like($err, qr/KE005.*3 problems with the extensions of table "public.e_many" prevent the change/s, 'E: several problems are counted in the message');
like($err, qr/distribution_column_type:/, 'E: ... and listed in the detail with their codes');
like($err, qr/extension_placement:/, 'E: ... all of them');
like($err, qr/access_method:/, 'E: ... the index among them');
is(q1(q{SELECT string_agg(code, ',' ORDER BY code) FROM kingres.table_change_report('distribute', 'public.e_many', '{"column": "o"}') WHERE severity = 'blocker' AND code IN ('access_method', 'distribution_column_type', 'extension_placement')}),
	'access_method,distribution_column_type,extension_placement', 'E: the report lists the same blockers with the codes the console reads');
is(q1(q{SELECT count(*) FROM kingres.table_change_report('distribute', 'public.b_ok', '{"column": "id"}') WHERE code IN ('access_method', 'distribution_column_type', 'extension_placement', 'table_access_method')}),
	'0', 'E: a table that is distributed already has no extension row');

# ---- F. the forwarded settings
my $before = -s $n2->logfile;
q1(q{SELECT count(*) FROM public.b_ok});
my $log = slurp_file($n2->logfile, $before);
unlike($log, qr/kingres_fx\.knob/, 'F: a setting that the local session does not have is not sent');
$before = -s $n2->logfile;
$n1->safe_psql('postgres', q{
	BEGIN;
	SET LOCAL kingres_fx.knob = 'abc';
	SELECT count(*) FROM public.b_ok;
	SET LOCAL kingres_fx.knob = 'def';
	SELECT count(*) FROM public.b_ok;
	COMMIT;
});
$log = slurp_file($n2->logfile, $before);
like($log, qr/SET LOCAL kingres_fx\.knob = 'abc'/, 'F: the value of the local session is applied on the remote transaction');
like($log, qr/SET LOCAL kingres_fx\.knob = 'def'/, 'F: ... and again when the session changes it');
$before = -s $n2->logfile;
$n1->safe_psql('postgres', q{
	BEGIN;
	SET LOCAL kingres_fx.knob = 'same';
	SELECT count(*) FROM public.b_ok;
	SELECT count(*) FROM public.b_ok;
	SELECT count(*) FROM public.b_ok;
	COMMIT;
});
$log = slurp_file($n2->logfile, $before);
my $n = () = $log =~ /SET LOCAL kingres_fx\.knob = 'same'/g;
is($n, 1, 'F: a value that did not change is not sent again in the same transaction');
$before = -s $n2->logfile;
$n1->safe_psql('postgres', q{SELECT count(*) FROM public.b_ok});
$log = slurp_file($n2->logfile, $before);
unlike($log, qr/SET LOCAL kingres_fx\.knob/, 'F: a session that did not set it sends nothing');

# ---- G. the schema of a new extension
q1(q{
	CREATE ROLE kfx_dev;
	CREATE SCHEMA kfx_open;
	GRANT CREATE ON SCHEMA kfx_open TO PUBLIC;
	CREATE SCHEMA kfx_group AUTHORIZATION kfx_dev;
	CREATE SCHEMA kfx_closed;
	REVOKE CREATE ON SCHEMA kfx_closed FROM PUBLIC;
	CREATE SCHEMA kfx_granted;
	GRANT CREATE ON SCHEMA kfx_granted TO kfx_dev;
});
for my $s (qw(kfx_open kfx_group kfx_granted))
{
	$err = err_of($n1, "CREATE EXTENSION kingres_fx_catch SCHEMA $s");
	like($err, qr/KE005.*cannot be made in schema "$s"/s, "G: SCHEMA $s, where a role that is not a superuser can create objects, is refused with KE005");
}
like(err_of($n1, q{CREATE EXTENSION kingres_fx_catch SCHEMA kfx_open}), qr/(PUBLIC|kfx_dev) can create objects in it/, 'G: the message names who can create');
$err = err_of($n1, "CREATE EXTENSION kingres_fx_catch SCHEMA kfx_closed");
unlike($err, qr/KE005/, 'G: a schema that only the installer can create in passes the rule');
$err = err_of($n1, "CREATE EXTENSION kingres_fx_catch SCHEMA public");
unlike($err, qr/KE005/, 'G: the schema public of PostgreSQL 15 and later (CREATE for pg_database_owner only) passes the rule');
$err = err_of($n1, "CREATE EXTENSION kingres_fx_nosu SCHEMA kfx_open");
like($err, qr/KE005/, 'G: the rule is for every listed extension');
is(q1(q{SELECT count(*) FROM pg_extension WHERE extname IN ('kingres_fx_catch', 'kingres_fx_nosu')}), '0', 'G: nothing was made');

done_testing();
