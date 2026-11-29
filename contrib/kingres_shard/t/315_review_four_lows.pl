# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/315_review_four_lows.pl: the lows of the fourth review of phase 15.
#   L1  the proof is not for a script: an extension with superuser = false has a script that runs as the role that makes it, and cannot use the proof
#   L2  a nested extension statement (in an event trigger of an administrator) does not take over the level of the proof of the outer statement
#   L3  no node address in the error and the context of a remote error, for a role that is not a superuser
#   and a real ALTER EXTENSION ... UPDATE ends its proof too

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('f4', 3);
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);
my ($host3, $port3) = ($n3->host, $n3->port);

for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE f4_maker LOGIN; GRANT CREATE ON DATABASE postgres TO f4_maker}); }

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

# --- L1
my $err = as_login($n1, 'f4_maker', q{CREATE EXTENSION kingres_fx_nosu VERSION '1.0'});
like($err, qr/ERROR:  42501: permission denied for function internal_ext_apply/, 'L1: the script of an extension with superuser = false cannot use the proof to make the nodes follow');
$err = as_login($n1, 'f4_maker', q{CREATE EXTENSION kingres_fx_nosu VERSION '1.1'});
like($err, qr/ERROR:  42501: permission denied for function internal_feature_lock/, '... nor to take the exclusive lock');
unlike($err, qr/remote node/, '... on this node, before any other node ran the script');
is(everywhere('kingres_fx_nosu'), '- - -', '... and nothing was made');

# --- a real update ends its proof
$err = as_login($n1, 'f4_maker', q{CREATE EXTENSION kingres_fx_pure});
is($err, '', 'a role makes an extension at 1.0') or diag($err);
like(as_login($n1, 'f4_maker', "BEGIN;\nALTER EXTENSION kingres_fx_pure UPDATE TO '1.1';\nSELECT kingres.internal_feature_lock(true, false)"), qr/ERROR:  42501: permission denied for function internal_feature_lock/,
	'the proof is gone after an ALTER EXTENSION UPDATE that updates');
$err = as_login($n1, 'f4_maker', q{ALTER EXTENSION kingres_fx_pure UPDATE TO '1.1'});
is($err, '', 'and the update itself goes through') or diag($err);
is(everywhere('kingres_fx_pure'), join(' ', ("1.1${AT}kingres_fx_pure") x 3), '... on every node');
$n1->safe_psql('postgres', q{DROP EXTENSION kingres_fx_pure});

# --- L2: an event trigger of an administrator that runs a statement of its own, which fails and is caught, inside the statement
$n1->safe_psql('postgres', q{
	CREATE FUNCTION public.f4_nested() RETURNS event_trigger LANGUAGE plpgsql AS $$
	BEGIN
		BEGIN
			DROP EXTENSION IF EXISTS plpgsql;
		EXCEPTION WHEN OTHERS THEN NULL;
		END;
	END $$;
	CREATE EVENT TRIGGER a_f4_nested ON ddl_command_end WHEN TAG IN ('CREATE EXTENSION') EXECUTE FUNCTION public.f4_nested()});
$err = as_login($n1, 'f4_maker', q{CREATE EXTENSION kingres_fx_pure});
is($err, '', 'L2: the nested statement that fails inside the statement does not take its proof away') or diag($err);
is(everywhere('kingres_fx_pure'), join(' ', ("1.0${AT}kingres_fx_pure") x 3), '... and the extension is on every node');
$n1->safe_psql('postgres', q{DROP EVENT TRIGGER a_f4_nested; DROP EXTENSION kingres_fx_pure});

# --- L3: a node whose own CREATE EXTENSION fails
$n3->safe_psql('postgres', q{CREATE SCHEMA IF NOT EXISTS kingres_fx_pure; CREATE TABLE kingres_fx_pure.marker (id int)});
# the schema that the extension of the maker left behind is the maker's (it stays when the extension goes): a superuser does not make an extension in it, so it goes first
$_->safe_psql('postgres', 'DROP SCHEMA IF EXISTS kingres_fx_pure CASCADE') for ($n1, $n2);
$err = as_login($n1, 'f4_maker', q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/ERROR:/, 'L3: a node that cannot make the extension fails the statement');
unlike($err, qr/\Q$host3\E|\b\Q$port3\E\b/, '... and the role is not told where that node is, in the message or the context');
like($err, qr/remote node 3\b/, '... but which one');
$err = err_of($n1, q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/remote node \Q$host3\E:\Q$port3\E/, 'a superuser has the address in the context');
$n3->safe_psql('postgres', q{DROP SCHEMA kingres_fx_pure CASCADE});

done_testing();
