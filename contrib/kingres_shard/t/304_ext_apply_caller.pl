# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/304_ext_apply_caller.pl: who may make the other nodes follow an extension (review of phase 15, M2).  kingres.internal_ext_apply is
# executable by PUBLIC because the event triggers of CREATE / ALTER / DROP EXTENSION run it as the role of the statement; it took the
# catalog lock of the map group primary and opened a write transaction on every node for ANY caller, so a login could repeat it in a loop.
# It now answers a superuser and the event triggers of an extension statement of the same transaction, nobody else.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row);

my @nodes = ext_cluster('ac', 3);
my ($n1, $n2, $n3) = @nodes;
my $AT = chr(64);

for my $n (@nodes) { $n->safe_psql('postgres', q{CREATE ROLE ac_plain LOGIN; CREATE ROLE ac_maker LOGIN; GRANT CREATE ON DATABASE postgres TO ac_maker}); }
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});

# --- a plain login
for my $op ('create', 'update', 'drop')
{
	my $err = err_of($n1, qq{SET ROLE ac_plain; SELECT kingres.internal_ext_apply('$op', 'kingres_fx_pure')});
	like($err, qr/ERROR:  42501: permission denied for function internal_ext_apply/, "internal_ext_apply('$op') is refused to a plain role");
}
my $err = err_of($n1, q{SET ROLE ac_plain; SELECT kingres.internal_ext_apply('create', 'kingres_fx_dep')});
like($err, qr/ERROR:  42501:/, 'also for an extension that is not there (the check comes first)');

# --- the role that may make the extension: the statement and the function work, the bare internal call does not
my ($rc, $out, $e2) = run_sql($n1, q{SET ROLE ac_maker; SELECT kingres.switch_extension_off('kingres_fx_pure')}, extra_params => ['-v', 'VERBOSITY=verbose']);
like($e2, qr/42501|must be owner/, 'a role that does not own the extension cannot drop it (PostgreSQL says so)');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), '- - -', 'cleaned');
($rc, $out, $e2) = run_sql($n1, q{SET ROLE ac_maker; SELECT kingres.switch_extension_on('kingres_fx_pure')}, extra_params => ['-v', 'VERBOSITY=verbose']);
is($e2, '', 'the maker creates the extension through the function: the event trigger makes every node follow') or diag($e2);
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), join(' ', ("1.0${AT}kingres_fx_pure") x 3), '... on every node');
$err = err_of($n1, q{SET ROLE ac_maker; SELECT kingres.internal_ext_apply('create', 'kingres_fx_pure')});
like($err, qr/ERROR:  42501: permission denied for function internal_ext_apply/, 'the maker cannot repeat the call on its own');
$err = err_of($n1, q{SET ROLE ac_maker; SELECT kingres.switch_extension_on('kingres_fx_pure')});
like($err, qr/ERROR:  42501: permission denied: making the other nodes follow an extension that exists here is for superusers/, 'switch_extension_on that only repeats what is here is for superusers');
$err = err_of($n1, q{SET ROLE ac_maker; SELECT kingres.switch_extension_off('kingres_fx_dep')});
like($err, qr/ERROR:  (42501|KE001|KE002)/, 'switch_extension_off of something that is not there is refused too');
$err = err_of($n1, q{SET ROLE ac_maker; DROP EXTENSION kingres_fx_pure});
is($err, '', 'the maker drops it with the statement (the event trigger is the caller of the apply)');
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), '- - -', '... on every node');

# a transaction that made an extension statement may not use the function for another name or after the extension is gone
$err = err_of($n1, q{SET ROLE ac_maker; BEGIN; CREATE EXTENSION kingres_fx_pure; SELECT kingres.internal_ext_apply('create', 'kingres_fx_dep'); ROLLBACK});
like($err, qr/ERROR:  42501:/, 'the proof of a create is the row of that extension made in this transaction, not any extension statement');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_mapgroup')});
$err = err_of($n1, q{SET ROLE ac_maker; BEGIN; CREATE EXTENSION kingres_fx_pure; SELECT kingres.internal_ext_apply('create', 'kingres_fx_mapgroup'); ROLLBACK});
like($err, qr/ERROR:  42501:/, '... nor is an extension that was made earlier by someone else');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_mapgroup')});

# --- a superuser may
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), join(' ', ("1.0${AT}kingres_fx_pure") x 3), 'a superuser makes the extension');
is($n1->safe_psql('postgres', q{SELECT kingres.internal_ext_apply('create', 'kingres_fx_pure')}), '0', 'and may repeat the call: nothing changes');
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_pure')});

done_testing();
