# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/312_feature_lock_proof.pl: a login cannot hold the feature lock or make the nodes follow an extension (second review of phase 15, N1).
# kingres.internal_feature_lock and kingres.internal_ext_apply are executable by PUBLIC (the event triggers of an extension statement run them
# as the role of the statement), and the proof that "an extension statement passed the hook" was set before the statement was checked, survived
# a rolled back savepoint and was never cleared: a plain role held the exclusive lock for as long as it liked and called internal_ext_apply in
# a loop.  The proof is now set when the statement has passed the checks and is about to have an effect, ends with the event trigger of the
# statement and with a sub-transaction that aborts; the shared lock is taken only inside an entry point, and the guard is not callable.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time sleep);
use KingresShardTest qw(run_sql start_psql finish_psql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('np', 2);
my ($n1, $n2) = @nodes;
my $AT = chr(64);

for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE np_plain LOGIN; CREATE ROLE np_maker LOGIN; GRANT CREATE ON DATABASE postgres TO np_maker}); }

sub as_plain
{
	my ($sql) = @_;
	return err_of($n1, "SET ROLE np_plain;\n$sql");
}

my $DENIED = qr/ERROR:  42501: permission denied for function internal_feature_lock/;

# --- the exclusive lock cannot be had with a statement that did nothing, or that was undone
like(as_plain("BEGIN;\nDROP EXTENSION IF EXISTS no_such_ext;\nSELECT kingres.internal_feature_lock(true, false)"), $DENIED,
	'DROP EXTENSION IF EXISTS of a name that is not there is no proof');
like(as_plain("BEGIN;\nCREATE EXTENSION IF NOT EXISTS plpgsql;\nSELECT kingres.internal_feature_lock(true, false)"), $DENIED,
	'CREATE EXTENSION IF NOT EXISTS of one that is there is no proof');
like(as_plain(q{DO $$ BEGIN
	BEGIN EXECUTE 'CREATE EXTENSION kingres_fx_pure SCHEMA public'; EXCEPTION WHEN OTHERS THEN NULL; END;
	PERFORM kingres.internal_feature_lock(true, false); END $$}), qr/42501/,
	'a statement that passed the hook and failed, in a sub-transaction that is rolled back, is no proof');
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), '- -', '... and made nothing');

# --- nor after the statement that was a proof is done
my ($rc, $out, $err) = run_sql($n1, "SET ROLE np_maker;\nBEGIN;\nCREATE EXTENSION kingres_fx_pure;\nSELECT kingres.internal_feature_lock(true, false)", extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, $DENIED, 'the proof ends with the event trigger of the statement that made it');
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), '- -', '... (the transaction was rolled back)');

# --- the shared lock and the guard: only through an entry point
like(as_plain("SELECT kingres.internal_feature_lock(false, false)"), $DENIED, 'the shared lock cannot be taken by a login');
like(as_plain("SELECT kingres.internal_feature_guard('sharding')"), qr/ERROR:  42501: permission denied for function internal_feature_guard/, 'nor through the guard');
like(as_plain("SELECT kingres.create_distributed_table('public.nothing', 'id')"), qr/ERROR:  (42501|42P01)/, 'an entry point is refused to a role that was not granted it');
$n1->safe_psql('postgres', q{SELECT kingres.internal_feature_lock(false, false)});
pass('a superuser can take it');

# --- internal_ext_apply
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_mapgroup')});
$n1->safe_psql('postgres', q{DROP EXTENSION kingres_fx_mapgroup});
for my $pre ("DROP EXTENSION IF EXISTS no_such_ext;", "CREATE EXTENSION IF NOT EXISTS plpgsql;")
{
	like(as_plain("BEGIN;\n$pre\nSELECT kingres.internal_ext_apply('drop', 'kingres_fx_mapgroup')"), qr/ERROR:  42501: permission denied for function internal_ext_apply/,
		"internal_ext_apply is refused after: $pre");
}
like(as_plain(q{DO $$ BEGIN
	BEGIN EXECUTE 'CREATE EXTENSION kingres_fx_pure SCHEMA public'; EXCEPTION WHEN OTHERS THEN NULL; END;
	PERFORM kingres.internal_ext_apply('drop', 'kingres_fx_mapgroup'); END $$}), qr/42501/, 'and after a statement that was undone with its sub-transaction');
($rc, $out, $err) = run_sql($n1, "SET ROLE np_maker;\nBEGIN;\nCREATE EXTENSION kingres_fx_pure;\nSELECT kingres.internal_ext_apply('drop', 'kingres_fx_mapgroup')", extra_params => ['-v', 'VERBOSITY=verbose']);
like($err, qr/ERROR:  42501: permission denied for function internal_ext_apply/, 'and after the statement is done');

# --- what the proof is for still works
$err = err_of($n1, "SET ROLE np_maker;\nSELECT kingres.switch_extension_on('kingres_fx_pure')");
is($err, '', 'a role that may make an extension makes it on every node') or diag($err);
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), join(' ', ("1.0${AT}kingres_fx_pure") x 2), '... on every node');
$err = err_of($n1, "SET ROLE np_maker;\nDROP EXTENSION kingres_fx_pure");
is($err, '', 'and drops it');
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), '- -', '... on every node');
# the schema that the maker's extension left behind is the maker's: a superuser does not make an extension in it
$_->safe_psql('postgres', 'DROP SCHEMA IF EXISTS kingres_fx_pure CASCADE') for @nodes;

# --- nothing of this stalls the others
my $t0 = time();
my ($r1, $o1, $e1) = run_sql($n1, q{SET statement_timeout = '5s'; SET kingres_shard.feature_lock_timeout = 500; SELECT kingres.switch_extension_on('kingres_fx_pure')});
is($e1, '', 'an extension operation is not held up by what the logins tried') or diag($e1);
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});

done_testing();
