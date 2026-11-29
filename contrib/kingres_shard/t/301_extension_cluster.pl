# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/301_extension_cluster.pl: create, update and drop of a managed extension on every node in one transaction (design/extension-management-phase15.md,
# "Cluster-wide install, upgrade and removal"), from the statement and from the three functions kingresd calls: the order of a cascade, the
# placement, the probe that refuses before anything is changed (KE003), the roll back when a node fails, the dependents of a drop (KE008),
# a role that is not a superuser (trusted extension), add_node, and what check_cluster reports.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql make_node);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row fixtures_conf);

my @nodes = ext_cluster('ec', 3);
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);

sub everywhere
{
	my ($name) = @_;
	return join(' ', map { ext_at($_, $name) || '-' } @nodes);
}

sub problems
{
	return $n1->safe_psql('postgres', q{SELECT coalesce(string_agg(check_name || ':' || node_id, ' ' ORDER BY check_name, node_id), '') FROM kingres.check_cluster()});
}

# a statement that changes one node only, as an administrator would: the event triggers are off for it
sub by_hand
{
	my ($node, $sql) = @_;
	$node->safe_psql('postgres', "ALTER EVENT TRIGGER kingres_extension_ddl_end DISABLE;\nALTER EVENT TRIGGER kingres_extension_drop DISABLE;\n$sql;\n"
		  . "ALTER EVENT TRIGGER kingres_extension_ddl_end ENABLE;\nALTER EVENT TRIGGER kingres_extension_drop ENABLE;");
}

is(problems(), '', 'a new cluster has no problem');

# --- create everywhere, from the function
my $res = $n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
like($res, qr/"state": "managed"/, 'switch_extension_on answers with the row');
is(everywhere('kingres_fx_pure'), join(' ', ("1.0${AT}kingres_fx_pure") x 3), 'the extension is on every node, at the registry default, in the schema of its control file');
is(join(' ', map { reg_row($_, 'kingres_fx_pure') } @nodes), join(' ', ('1.0:managed') x 3), 'every node has its row, managed');
is(problems(), '', 'check_cluster has nothing to say');
is($n1->safe_psql('postgres', q{SELECT kingres_fx_pure.version()}), '1.0', 'it works');
is($n3->safe_psql('postgres', q{SELECT kingres_fx_pure.version()}), '1.0', '... on the other nodes');
$res = $n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
like($res, qr/"nodesChanged": 0/, 'a repeat changes nothing');

# --- the same from the statement, with a cascade: the extension that others require is made first on every node
$n1->safe_psql('postgres', q{CREATE EXTENSION kingres_fx_dep VERSION '1.1' CASCADE});
is(everywhere('kingres_fx_dep'), join(' ', ("1.1${AT}kingres_fx_dep") x 3), 'CREATE EXTENSION from psql is made on every node too');
is(everywhere('kingres_fx_pure'), join(' ', ("1.0${AT}kingres_fx_pure") x 3), '... and the one it requires was already there');
$n1->safe_psql('postgres', q{DROP EXTENSION kingres_fx_dep});
is(everywhere('kingres_fx_dep'), '- - -', 'DROP EXTENSION is made on every node');
is(join('', map { reg_row($_, 'kingres_fx_dep') } @nodes), '', '... and the rows are gone');

# the cascade of a second one that requires one that is not there yet
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
is(everywhere('kingres_fx_pure'), '- - -', 'switch_extension_off drops it on every node');
$n1->safe_psql('postgres', q{CREATE EXTENSION kingres_fx_dep CASCADE});
is(everywhere('kingres_fx_pure') . '/' . everywhere('kingres_fx_dep'),
	join(' ', ("1.0${AT}kingres_fx_pure") x 3) . '/' . join(' ', ("1.0${AT}kingres_fx_dep") x 3), 'CASCADE makes both, the required one first, on every node');
my $order = $n3->safe_psql('postgres', q{SELECT string_agg(name, ',' ORDER BY installed_at, name) FROM kingres.extension_registry WHERE name LIKE 'kingres_fx_%'});
is($order, 'kingres_fx_pure,kingres_fx_dep', 'the rows of the other nodes keep that order');

# --- update, from the function and from the statement
$res = $n1->safe_psql('postgres', q{SELECT kingres.update_extension('kingres_fx_pure', '1.1')});
like($res, qr/"version": "1.1"/, 'update_extension answers with the row');
is(everywhere('kingres_fx_pure'), join(' ', ("1.1${AT}kingres_fx_pure") x 3), 'the update is on every node');
is($n2->safe_psql('postgres', q{SELECT kingres_fx_pure.version()}), '1.1', 'the update script ran on the other nodes');
is(join(' ', map { reg_row($_, 'kingres_fx_pure') } @nodes), join(' ', ('1.1:managed') x 3), 'every row says 1.1');
$n1->safe_psql('postgres', q{ALTER EXTENSION kingres_fx_dep UPDATE TO '1.1'});
is(everywhere('kingres_fx_dep'), join(' ', ("1.1${AT}kingres_fx_dep") x 3), 'ALTER EXTENSION ... UPDATE from psql is on every node');
$n1->safe_psql('postgres', q{DROP EXTENSION kingres_fx_dep});

# --- placement: an extension for the map group only
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_mapgroup')});
is(everywhere('kingres_fx_mapgroup'), "1.0${AT}kingres_fx_mapgroup - -", 'an extension of placement mapGroup is on the map group only');
is(reg_row($n1, 'kingres_fx_mapgroup'), '1.0:managed', '... and has its row there');
is(problems(), '', 'check_cluster does not report the map group extension as missing on the other nodes');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_mapgroup')});

# --- KE003: the nodes are asked first, and nothing is changed anywhere
$n3->safe_psql('postgres', q{ALTER SYSTEM SET extension_control_path = '$system'});
$n3->reload;
sleep 1;
my $err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
like($err, qr/ERROR:  KE003: node 3 does not have version 1\.0 of extension "kingres_fx_lock"/, 'KE003 names the node that lacks the version');
is(everywhere('kingres_fx_lock'), '- - -', '... and the node that could have had it does not have it');
is(join('', map { reg_row($_, 'kingres_fx_lock') } @nodes), '', '... nor a row');
$n3->safe_psql('postgres', q{ALTER SYSTEM RESET extension_control_path});
$n3->reload;
# a node with another version
by_hand($n2, q{CREATE EXTENSION kingres_fx_lock VERSION '1.0'});
$err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lock', '1.1')});
like($err, qr/ERROR:  KE003: node 2 has extension "kingres_fx_lock" at version 1\.0 and this node has 1\.1/, 'KE003 for a node that has another version');
is(everywhere('kingres_fx_lock'), '- 1.0' . $AT . 'kingres_fx_lock -', '... nothing was changed on any node');
like(problems(), qr/^$|extension_unmanaged/, 'check_cluster does not call it a problem of the cluster operation');
by_hand($n2, q{DROP EXTENSION kingres_fx_lock});
is(everywhere('kingres_fx_lock'), '- - -', 'cleaned');

# --- a node fails in the middle: the whole statement rolls back
$n3->safe_psql('postgres', q{CREATE SCHEMA kingres_fx_lock; CREATE TABLE kingres_fx_lock.marker (id int)});
$err = err_of($n1, q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
like($err, qr/ERROR:.*already exists/s, 'a node that cannot make the extension fails the statement');
is(everywhere('kingres_fx_lock'), '- - -', '... and no node has it');
is(join('', map { reg_row($_, 'kingres_fx_lock') } @nodes), '', '... nor a row');
is(problems(), '', 'check_cluster has nothing to say');
$n3->safe_psql('postgres', q{DROP SCHEMA kingres_fx_lock CASCADE});
is($n1->safe_psql('postgres', q{SELECT count(*) FROM pg_prepared_xacts}) + $n2->safe_psql('postgres', q{SELECT count(*) FROM pg_prepared_xacts})
	+ $n3->safe_psql('postgres', q{SELECT count(*) FROM pg_prepared_xacts}), 0, 'no prepared transaction is left behind');

# --- KE008: dependents, on this node and on another one; never a cascade
$n3->safe_psql('postgres', q{CREATE TABLE public.ec_user (id int, c kingres_fx_pure.shade)});
$err = err_of($n1, q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
like($err, qr/ERROR:  KE008: extension "kingres_fx_pure" is used by 1 objects on node 3/, 'KE008 when something on another node depends on the extension');
is(everywhere('kingres_fx_pure'), join(' ', ("1.1${AT}kingres_fx_pure") x 3), '... and it is still on every node');
$n3->safe_psql('postgres', q{DROP TABLE public.ec_user});
$n1->safe_psql('postgres', q{CREATE TABLE public.ec_user (id int, c kingres_fx_pure.shade)});
$err = err_of($n1, q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
like($err, qr/ERROR:  KE008: extension kingres_fx_pure is used by 1 objects/, 'KE008 when something here depends on it');
like($err, qr/ec_user/, '... and the detail names the object');
$err = err_of($n1, q{DROP EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  2BP01:/, 'DROP EXTENSION without CASCADE is refused by PostgreSQL too');
$n1->safe_psql('postgres', q{DROP TABLE public.ec_user});
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
is(everywhere('kingres_fx_pure'), '- - -', 'with nothing left that depends on it it is dropped on every node');

# --- a role that is not a superuser: kingres_fx_pure is trusted, so a role with CREATE on the database makes it; the other nodes follow as that role
for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE ec_user LOGIN; GRANT CREATE ON DATABASE postgres TO ec_user}); }
my ($rc, $out, $e2) = run_sql($n1, q{SET ROLE ec_user; SELECT kingres.switch_extension_on('kingres_fx_pure')}, extra_params => ['-v', 'VERBOSITY=verbose']);
is($e2, '', 'a role that is not a superuser makes a trusted extension on every node') or diag($e2);
is(everywhere('kingres_fx_pure'), join(' ', ("1.0${AT}kingres_fx_pure") x 3), '... on every node');
is(join(' ', map { reg_row($_, 'kingres_fx_pure') } @nodes), join(' ', ('1.0:managed') x 3), '... and the rows are written although the role has no privilege on the table');
is($n2->safe_psql('postgres', q{SELECT pg_get_userbyid(extowner) FROM pg_extension WHERE extname = 'kingres_fx_pure'}), 'ec_user', '... owned by the role on the other nodes too');
($rc, $out, $e2) = run_sql($n1, q{SET ROLE ec_user; INSERT INTO kingres.extension_registry (name, version, schema_name, state) VALUES ('x', '1', 'x', 'managed')});
like($e2, qr/permission denied/, 'the role cannot write the registry of installed extensions itself');
$err = err_of($n1, q{SET ROLE ec_user; SELECT kingres.internal_ext_apply('create', 'kingres_fx_dep')});
like($err, qr/ERROR:  42501: permission denied for function internal_ext_apply/, 'kingres.internal_ext_apply is refused to a role that has made no extension statement (t/304 has the rest)');
$err = err_of($n1, q{SET ROLE ec_user; SELECT kingres.switch_extension_on('kingres_fx_dep')});
like($err, qr/ERROR:  (42501|0A000):/, 'an extension that is not trusted is refused to that role as PostgreSQL refuses it');
is(everywhere('kingres_fx_dep'), '- - -', '... on every node');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
is(everywhere('kingres_fx_pure'), '- - -', 'cleaned');

# --- add_node: the managed extensions come before anything else
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure', '1.1')});
$n1->safe_psql('postgres', q{CREATE TABLE public.ec_t (id int PRIMARY KEY, c kingres_fx_pure.shade)});
$n1->safe_psql('postgres', q{SELECT kingres.create_distributed_table('public.ec_t', 'id', bucket_count => 6)});
my $n4 = make_node('ec4', extra => fixtures_conf());
$n4->safe_psql('postgres', q{CREATE EXTENSION kingres_shard});
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('%s', %d)", $n4->host, $n4->port));
is(ext_at($n4, 'kingres_fx_pure'), "1.1${AT}kingres_fx_pure", 'a node that is added gets the extension of the cluster, at its version');
is(reg_row($n4, 'kingres_fx_pure'), '1.1:managed', '... and its row');
is($n4->safe_psql('postgres', q{SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relname LIKE 'ec_t%' AND n.nspname = 'public'}) > 0 ? 1 : 0, 1,
	'... so that the distributed table, whose column has its type, could be made on it');
is(problems(), '', 'check_cluster has nothing to say about four nodes');

# a node that lacks the version is refused before it is changed
my $n5 = make_node('ec5');
$n5->safe_psql('postgres', q{CREATE EXTENSION kingres_shard});
$err = err_of($n1, sprintf("SELECT kingres.add_node('%s', %d)", $n5->host, $n5->port));
like($err, qr/ERROR:  KE004: the new node .* does not have version 1\.1 of extension "kingres_fx_pure"/, 'add_node of a node without the extension files is KE003');
is(ext_at($n5, 'kingres_fx_pure'), '', '... and it has not been changed');
is($n1->safe_psql('postgres', q{SELECT count(*) FROM kingres.node}), '4', '... nor registered');

# --- check_cluster
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_dep', '1.1')});
is(problems(), '', 'a managed extension on four nodes: nothing to report');
by_hand($n3, q{DROP EXTENSION kingres_fx_dep});
like(problems(), qr/extension_missing:3/, 'check_cluster: an extension that a node lost');
by_hand($n3, q{CREATE EXTENSION kingres_fx_dep VERSION '1.0'});
like(problems(), qr/extension_version_differs:3/, 'check_cluster: an extension at another version');
by_hand($n3, q{ALTER EXTENSION kingres_fx_dep UPDATE TO '1.1'});
is(problems(), '', 'repaired by hand: nothing to report') or diag(problems());

done_testing();
