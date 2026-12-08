# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/309_guarded_entries.pl: the entry points that use a feature (review of phase 15, L4).  Their work is in kingres.internal_<name>_body and the
# function that a role calls asks the guard first (KE007).  A role that was granted EXECUTE on the old function before the update keeps the
# grant on the body (the update only revoked PUBLIC) and so could call the body and skip the guard; and a role that is granted EXECUTE on the
# entry point later could not call it at all, because the entry point called the body with the rights of the caller.
#   - after ALTER EXTENSION ... UPDATE the bodies are closed to every role but the owner, the roles that could call the old function can call the
#     entry point, and the guard holds for them;
#   - a role that is granted EXECUTE on an entry point (a table owner, say) gets from it what it got from the old function: the entry point does not
#     refuse it for the body.  (These functions are for superusers; a role that is not one fails in the work itself, with the same answer as before.)

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql make_node);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row fixtures_conf);

my @entries = (
	'create_distributed_table(regclass, name, regclass, int)',
	'create_reference_table(regclass)',
	'create_distributed_table_concurrently(regclass, name, regclass, int)',
	'create_reference_table_concurrently(regclass)',
	'distribute_schema(regnamespace, int)',
	'move_bucket(int, int, int)',
	'split_bucket(int, int, int, text)',
);

sub can_run
{
	my ($node, $role, $fn) = @_;
	return $node->safe_psql('postgres', "SELECT has_function_privilege('$role', '$fn'::regprocedure, 'EXECUTE')");
}

# --- the update: a role that was granted EXECUTE on the old functions
my $n0 = make_node('ge0', extra => fixtures_conf());
$n0->safe_psql('postgres', q{CREATE ROLE ge_direct LOGIN; CREATE EXTENSION kingres_shard VERSION '0.9'});
$n0->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n0->host, $n0->port));
$n0->safe_psql('postgres', q{CREATE TABLE public.ge_t (id int PRIMARY KEY); GRANT ALL ON public.ge_t TO ge_direct; GRANT USAGE, CREATE ON SCHEMA public TO ge_direct});
for my $e (@entries) { $n0->safe_psql('postgres', "GRANT EXECUTE ON FUNCTION kingres.$e TO ge_direct"); }
is(can_run($n0, 'ge_direct', 'kingres.create_distributed_table(regclass, name, regclass, int)'), 't', '0.9: the role can call create_distributed_table');
my @call = (extra_params => ['-U', 'ge_direct', '-v', 'VERBOSITY=verbose']);
my ($rc, $out, $err9) = run_sql($n0, q{SELECT kingres.create_distributed_table('public.ge_t', 'id')}, @call);
($err9) = $err9 =~ /(ERROR:  [^\n]*)/;
note("a role that is not a superuser gets, at 0.9, from the same call: " . ($err9 // '(nothing)'));
$n0->safe_psql('postgres', q{ALTER EXTENSION kingres_shard UPDATE});	# to the current version: written for 0.10, the first with the guards; a later version keeps them, and the calls below need the current one on every node
for my $e (@entries)
{
	(my $body = $e) =~ s/^(\w+)\(/internal_$1_body(/;
	is(can_run($n0, 'ge_direct', "kingres.$e"), 't', "0.11: the role still can call the entry point $e");
	is(can_run($n0, 'ge_direct', "kingres.$body"), 'f', "... and cannot call its body $body");
	is(can_run($n0, 'public', "kingres.$body"), 'f', "... nor can PUBLIC");
}
# the call reaches the work as it did: the same answer as before the update, and not a refusal of the body
(undef, undef, my $err10) = run_sql($n0, q{SELECT kingres.create_distributed_table('public.ge_t', 'id')}, @call);
($err10) = $err10 =~ /(ERROR:  [^\n]*)/;
unlike($err10 // '', qr/internal_create_distributed_table_body/, 'a role that may call the entry point is not refused by the body (a table owner can still call the public function)');
is($err10, $err9, '... and gets the answer that it got at 0.9');
$n0->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_lock')});
(undef, undef, $err10) = run_sql($n0, q{SELECT kingres.internal_create_distributed_table_body('public.ge_t', 'id')}, @call);
like($err10, qr/ERROR:  42501: permission denied for function internal_create_distributed_table_body/, 'the role cannot call the body, which has no guard');
(undef, undef, $err10) = run_sql($n0, q{SELECT kingres.create_distributed_table('public.ge_t', 'id')}, @call);
like($err10, qr/ERROR:  KE007: feature sharding is locked in this database by extension kingres_fx_lock/, 'the entry point asks the guard for it: KE007');
is($n0->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table}), '0', '... and nothing was distributed');
is($n0->safe_psql('postgres', q{SELECT has_function_privilege(current_user, 'kingres.internal_create_distributed_table_body(regclass, name, regclass, int)'::regprocedure, 'EXECUTE')}), 't', 'the owner of the extension (a superuser) can still call the body');
for my $name ('create_reference_table', 'distribute_schema')
{
	my $arg = $name eq 'distribute_schema' ? q{'public'} : q{'public.ge_t'};
	(undef, undef, $err10) = run_sql($n0, "SELECT kingres.$name($arg)", @call);
	like($err10, qr/ERROR:  KE007:/, "$name: the guard holds for a role that was granted the old function");
}
$n0->safe_psql('postgres', q{SELECT kingres.switch_extension_off('kingres_fx_lock')});

# --- a superuser through the entry point, in the same session: the work is done
$n0->safe_psql('postgres', q{SELECT kingres.create_distributed_table('public.ge_t', 'id')});
is($n0->safe_psql('postgres', q{SELECT count(*) FROM kingres.dist_table}), '1', 'the entry point does the work for a superuser');
$n0->safe_psql('postgres', q{SELECT kingres.undistribute_table('public.ge_t')});

done_testing();
