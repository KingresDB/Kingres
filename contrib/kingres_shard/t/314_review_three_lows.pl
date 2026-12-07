# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/314_review_three_lows.pl: the lows of the third review of phase 15.
#   L2  a sub-transaction that aborts inside the script of an extension (a caught error) does not take the proof of the statement that is running:
#       a role that may make a trusted extension makes and updates one whose script has such an error
#   L5  the proof ends with its statement (the hook clears it): after DROP EXTENSION, after ALTER EXTENSION UPDATE, after a DROP IF EXISTS that failed
#   L1  an extension that locks features and that a CASCADE makes for another one is for a superuser too
#   L3  no address of a node in the messages about its version, for a role that is not a superuser
#   L4  (SQL, 'SET' of the role: t/313 has the recovery through SET ROLE)

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('t3', 3);
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);
my ($host2, $port2) = ($n2->host, $n2->port);

for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE t3_maker LOGIN; CREATE ROLE t3_plain LOGIN; GRANT CREATE ON DATABASE postgres TO t3_maker}); }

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

my $DENIED = qr/ERROR:  42501: permission denied for function internal_feature_lock/;

# --- L2
my $err = as_login($n1, 't3_maker', q{CREATE EXTENSION kingres_fx_catch});
is($err, '', 'L2: a role makes a trusted extension whose script catches an error') or diag($err);
is(everywhere('kingres_fx_catch'), join(' ', ("1.0${AT}kingres_fx_catch") x 3), '... on every node');
$err = as_login($n1, 't3_maker', q{ALTER EXTENSION kingres_fx_catch UPDATE TO '1.1'});
is($err, '', '... and updates it, the update script catching an error too') or diag($err);
is(everywhere('kingres_fx_catch'), join(' ', ("1.1${AT}kingres_fx_catch") x 3), '... on every node');

# --- L5: the proof ends with its statement
like(as_login($n1, 't3_maker', "BEGIN;
ALTER EXTENSION kingres_fx_catch UPDATE TO '1.1';
SELECT kingres.internal_feature_lock(true, false)"), $DENIED, 'L5: the proof is gone after ALTER EXTENSION UPDATE');
like(as_login($n1, 't3_maker', "BEGIN;\nDROP EXTENSION kingres_fx_catch;\nSELECT kingres.internal_feature_lock(true, false)"), $DENIED, 'L5: the proof is gone after DROP EXTENSION');
is(everywhere('kingres_fx_catch'), join(' ', ("1.1${AT}kingres_fx_catch") x 3), '... (that transaction was rolled back)');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
$err = as_login($n1, 't3_plain', q{DO $$ BEGIN
	BEGIN EXECUTE 'DROP EXTENSION IF EXISTS kingres_fx_pure'; EXCEPTION WHEN OTHERS THEN NULL; END;
	PERFORM kingres.internal_feature_lock(true, false); END $$});
like($err, qr/42501/, 'L5: DROP EXTENSION IF EXISTS of an extension that the role does not own sets the proof and fails: nothing is left');
is(everywhere('kingres_fx_pure'), join(' ', ("1.0${AT}kingres_fx_pure") x 3), '... and the extension is still there');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure'); SELECT kingres.switch_extension_off('kingres_fx_catch')});

# --- L1
$err = as_login($n1, 't3_maker', q{CREATE EXTENSION kingres_fx_lockreq CASCADE});
like($err, qr/ERROR:  42501: permission denied: making extension kingres_fx_lock, which locks or needs free features of the database, is for superusers/, 'L1: a CASCADE that would make an extension that locks features is for a superuser');
is(everywhere('kingres_fx_lock') . everywhere('kingres_fx_lockreq'), '- - -- - -', '... nothing was made');
$n1->safe_psql('postgres', q{CREATE EXTENSION kingres_fx_lockreq CASCADE});
is(everywhere('kingres_fx_lockreq'), join(' ', ("1.0${AT}kingres_fx_lockreq") x 3), 'a superuser can');
$n1->safe_psql('postgres', q{DROP EXTENSION kingres_fx_lockreq; DROP EXTENSION kingres_fx_lock});

# --- L4: a membership of a superuser role that grants no SET is no power
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure'); CREATE ROLE t3_su NOLOGIN SUPERUSER; CREATE ROLE t3_nosets LOGIN; GRANT t3_su TO t3_nosets WITH SET FALSE, INHERIT FALSE});
$n1->safe_psql('postgres', q{UPDATE kingres.extension_registry SET state = 'partial' WHERE name = 'kingres_fx_pure'});
as_login($n1, 't3_nosets', q{SELECT kingres.internal_ext_sync('kingres_fx_pure')});
is(reg_row($n1, 'kingres_fx_pure'), '1.0:partial', 'L4: a login whose membership of a superuser role has neither SET nor INHERIT leaves the partial row alone');
$n1->safe_psql('postgres', q{SELECT kingres.internal_ext_sync('kingres_fx_pure'); SELECT kingres.switch_extension_off('kingres_fx_pure')});

# --- L3: a node that runs another version of kingres_shard and does not accept the session of this node
my $VER = quotemeta($n1->safe_psql('postgres', q{SELECT extversion FROM pg_extension WHERE extname = 'kingres_shard'}));
$n2->safe_psql('postgres', q{SET kingres_shard.enable_routing = off; UPDATE pg_extension SET extversion = '0.3' WHERE extname = 'kingres_shard'; UPDATE kingres.cluster_secret SET secret = decode(repeat('ab', 40), 'hex')});
$err = as_login($n1, 't3_maker', q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  [0-9A-Z]{5}: node 2 runs kingres_shard 0\.3, this node runs $VER/, 'L3: the role is told the node by its id and the versions');
unlike($err, qr/\Q$host2\E|\b\Q$port2\E\b/, '... and not where it is');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/node \S*\Q$host2\E:\Q$port2\E runs kingres_shard 0\.3, this node runs $VER|node 2 \(\Q$host2\E:\Q$port2\E\) runs/, 'a superuser has the address');

done_testing();
