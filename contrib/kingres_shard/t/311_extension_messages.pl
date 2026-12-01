# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/311_extension_messages.pl: the messages of KE003 and KE008 do not give the address of another node to the role that caused them (review of
# phase 15, L7).  A role that may make a trusted extension is told which node lacks the version (the node id), not its host and port; a
# superuser has the address in the DETAIL, and the server log has it for every error.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('ms', 3);
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);
my ($host, $port) = ($n3->host, $n3->port);

for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE ms_maker LOGIN; GRANT CREATE ON DATABASE postgres TO ms_maker}); }

sub as_login
{
	my ($node, $role, $sql) = @_;
	my ($rc, $out, $err) = run_sql($node, $sql, extra_params => ['-U', $role, '-v', 'VERBOSITY=verbose']);
	return $err;
}

# --- KE003: a node lacks the version
$n3->safe_psql('postgres', q{ALTER SYSTEM SET extension_control_path = '$system'});
$n3->reload;
sleep 1;
my $err = as_login($n1, 'ms_maker', q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  KE003: node 3 does not have version 1\.0 of extension "kingres_fx_pure"/, 'KE003 names the node by its id');
unlike($err, qr/\Q$host\E/, '... and a role that is not a superuser is not told its host');
unlike($err, qr/\b\Q$port\E\b/, '... or its port');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  KE003: node 3 does not have version 1\.0/, 'the same for a superuser');
like($err, qr/DETAIL:  Node 3 is \Q$host\E:\Q$port\E\./, '... who has the address in the DETAIL');
my $log = slurp_file($n1->logfile);
like($log, qr/DETAIL:  Node 3 is \Q$host\E:\Q$port\E\./, 'the server log has the address of the node');
is(ext_at($n1, 'kingres_fx_pure'), '', 'nothing was made');
$n3->safe_psql('postgres', q{ALTER SYSTEM RESET extension_control_path});
$n3->reload;
sleep 1;

# --- KE003: a node has another version
$n3->safe_psql('postgres', q{ALTER EVENT TRIGGER kingres_extension_ddl_end DISABLE; CREATE EXTENSION kingres_fx_pure VERSION '1.1'; ALTER EVENT TRIGGER kingres_extension_ddl_end ENABLE});
$err = as_login($n1, 'ms_maker', q{CREATE EXTENSION kingres_fx_pure VERSION '1.0'});
like($err, qr/ERROR:  KE003: node 3 has extension "kingres_fx_pure" at version 1\.1 and this node has 1\.0/, 'KE003 for another version names the node by its id');
unlike($err, qr/\Q$host\E|\b\Q$port\E\b/, '... without its address');
$n3->safe_psql('postgres', q{ALTER EVENT TRIGGER kingres_extension_drop DISABLE; DROP EXTENSION kingres_fx_pure; ALTER EVENT TRIGGER kingres_extension_drop ENABLE});

# --- KE008: something on another node depends on the extension
$err = as_login($n1, 'ms_maker', q{CREATE EXTENSION kingres_fx_pure});
is($err, '', 'the role makes the extension on every node') or diag($err);
$n3->safe_psql('postgres', q{CREATE TABLE public.ms_user (id int, c kingres_fx_pure.shade)});
$err = as_login($n1, 'ms_maker', q{DROP EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  KE008: extension "kingres_fx_pure" is used by 1 objects on node 3/, 'KE008 names the node by its id');
unlike($err, qr/\Q$host\E|\b\Q$port\E\b/, '... without its address, for the role');
$err = err_of($n1, q{DROP EXTENSION kingres_fx_pure});
like($err, qr/DETAIL:  Node 3 is \Q$host\E:\Q$port\E\./, '... and a superuser has it in the DETAIL');
$n3->safe_psql('postgres', q{DROP TABLE public.ms_user});
$n1->safe_psql('postgres', q{DROP EXTENSION kingres_fx_pure});

done_testing();
