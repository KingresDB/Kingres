# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/313_review_two_lows.pl: the lows of the second review of phase 15 (L-b to L-g, I-1):
#   L-b  DROP EXTENSION of an unlisted extension CASCADE takes a managed one that requires it: KE008
#   L-c  add_node does all its checks that need nothing of kingres_shard before it commits the extensions on the new node
#   L-d  the untrusted-schema refusal covers SET SCHEMA, ADD, DROP and DROP ... CASCADE too
#   L-e  a superuser that is connected as another role and uses SET ROLE can recover a partial row
#   L-f  an entry that locks features is for a superuser, whatever the control file says about trusted
#   L-g  no address of a node in the errors of an extension operation for a role that is not a superuser
#   I-1  check_cluster reports a node whose extension probe fails

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql make_node);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row fixtures_conf);

my @nodes = ext_cluster('r2', 3);
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);
my ($host3, $port3) = ($n3->host, $n3->port);

for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE r2_maker LOGIN; GRANT CREATE ON DATABASE postgres TO r2_maker}); }

sub as_login
{
	my ($node, $role, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, $sql, extra_params => ['-U', $role, '-v', 'VERBOSITY=verbose']);
	return $err;
}

sub everywhere
{
	my ($name) = @_;
	return join(' ', map { ext_at($_, $name) || '-' } @nodes);
}

# --- L-b
for my $n (@nodes) { $n->safe_psql('postgres', "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION pg_trgm"); }
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_cascade')});
like(everywhere('kingres_fx_cascade'), qr/^1\.0\@kingres_fx_cascade 1\.0\@kingres_fx_cascade 1\.0\@kingres_fx_cascade$/, 'a managed extension that requires an unlisted one (made by hand on every node) is on every node');
my $err = err_of($n1, q{DROP EXTENSION pg_trgm CASCADE});
like($err, qr/ERROR:  KE008: extension "kingres_fx_cascade" is managed by KingresDB and cannot be dropped as a dependency of another extension/, 'L-b: DROP EXTENSION pg_trgm CASCADE does not take the managed extension that requires it');
like(everywhere('kingres_fx_cascade'), qr/^1\.0\@\S+ 1\.0\@\S+ 1\.0\@\S+$/, '... it is still on every node');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_cascade')});
for my $n (@nodes) { $n->safe_psql('postgres', q{DROP EXTENSION pg_trgm}); }

# --- L-d
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure'); CREATE TABLE public.r2_t (id int); CREATE SCHEMA r2_s});
$n1->safe_psql('postgres', q{GRANT CREATE ON SCHEMA kingres TO PUBLIC});
for my $sql ('ALTER EXTENSION kingres_fx_pure SET SCHEMA r2_s', 'ALTER EXTENSION kingres_fx_pure ADD TABLE public.r2_t', 'ALTER EXTENSION kingres_fx_pure DROP TABLE public.r2_t',
	'DROP EXTENSION kingres_fx_pure CASCADE')
{
	like(err_of($n1, $sql), qr/ERROR:  55000: the registry of extensions cannot be trusted/, "L-d: $sql is refused while the schema kingres is not closed");
}
unlike(err_of($n1, q{DROP EXTENSION kingres_fx_pure}), qr/ERROR:  55000/, '... plain DROP EXTENSION is the way to clean up');
$n1->safe_psql('postgres', q{REVOKE CREATE ON SCHEMA kingres FROM PUBLIC});
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
is(everywhere('kingres_fx_pure'), '- - -', 'cleaned');

# --- L-e
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
$n1->safe_psql('postgres', q{CREATE ROLE r2_su NOLOGIN SUPERUSER; CREATE ROLE r2_login LOGIN; GRANT r2_su TO r2_login});
$n1->safe_psql('postgres', q{UPDATE kingres.extension_registry SET state = 'partial' WHERE name = 'kingres_fx_pure'});
as_login($n1, 'r2_maker', q{SELECT kingres.internal_ext_sync('kingres_fx_pure')});
is(reg_row($n1, 'kingres_fx_pure'), '1.0:partial', 'L-e: a login that is not a superuser and not a member of a superuser role leaves the partial row alone');
as_login($n1, 'r2_login', "SET ROLE r2_su;\nSELECT kingres.internal_ext_sync('kingres_fx_pure')");
is(reg_row($n1, 'kingres_fx_pure'), '1.0:managed', '... a login that is a member of a superuser role and uses SET ROLE to it recovers it');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});

# --- L-f: kingres_fx_lock says trusted = true in its control file and locks sharding
$err = as_login($n1, 'r2_maker', q{CREATE EXTENSION kingres_fx_lock});
like($err, qr/ERROR:  42501: extension "kingres_fx_lock" locks or needs free features of the database: only a superuser may make it/, 'L-f: a role that may make trusted extensions cannot make one that locks features');
is(everywhere('kingres_fx_lock'), '- - -', '... nothing was made');
$err = as_login($n1, 'r2_maker', q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
like($err, qr/ERROR:  42501: extension "kingres_fx_lock" locks/, '... nor through the function');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
is(everywhere('kingres_fx_lock'), join(' ', ("1.0${AT}kingres_fx_lock") x 3), 'a superuser can');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_lock')});

# --- L-g: a node that is down
$n3->stop;
$err = as_login($n1, 'r2_maker', q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  [0-9A-Z]{5}: could not connect to node 3\b/, 'L-g: the role is told which node by its id');
unlike($err, qr/\Q$host3\E|\b\Q$port3\E\b/, '... and not where it is');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/could not connect to node 3 \(\Q$host3\E:\Q$port3\E\)|could not connect to node \Q$host3\E:\Q$port3\E/, 'a superuser has the address');
$n3->start;
sleep 1;

# --- L-c: a node that lacks a role of the cluster is refused before the managed extensions are committed on it
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE r2_owner}); }
$n1->safe_psql('postgres', q{CREATE TABLE public.r2_d (id int PRIMARY KEY); ALTER TABLE public.r2_d OWNER TO r2_owner; SELECT kingres.create_distributed_table('public.r2_d', 'id', bucket_count => 6)});
my $n4 = make_node('r24', extra => fixtures_conf());
$err = err_of($n1, sprintf("SELECT kingres.add_node('%s', %d)", $n4->host, $n4->port));
like($err, qr/ERROR:  .*the roles r2_owner own tables or hold privileges on them in this cluster and do not exist on the new node/, 'L-c: add_node of a node without the role of a table is refused');
is(ext_at($n4, 'kingres_fx_pure'), '', '... and the managed extension was not made on it');
$n1->safe_psql('postgres', q{SELECT kingres.undistribute_table('public.r2_d'); SELECT kingres.switch_extension_off('kingres_fx_pure')});

# --- I-1: a node that answers the base check and fails the extension probes
$n2->safe_psql('postgres', q{SET kingres_shard.enable_routing = off; ALTER EXTENSION kingres_shard DROP FUNCTION kingres.extension_registry_version(); DROP FUNCTION kingres.extension_registry_version()});
my $p = $n1->safe_psql('postgres', q{SELECT coalesce(string_agg(check_name || ':' || node_id, ' ' ORDER BY check_name, node_id), '') FROM kingres.check_cluster()});
like($p, qr/extension_check_failed:2/, 'I-1: check_cluster reports the node whose extension probe failed, it does not drop it');

done_testing();
