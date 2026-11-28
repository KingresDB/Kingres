# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/307_extension_trust.pl: the registry check does not open when what it stands on cannot be trusted (review of phase 15, L1 and L2).
# L1: when the schema "kingres" is not closed any more (a superuser granted CREATE on it to everybody), the check at CREATE EXTENSION and
#     ALTER EXTENSION used to be skipped as if kingres_shard were not installed; it now refuses.
# L2: a node that is not part of a cluster accepts the claim "this session was opened by another node" without proof (there is no secret to
#     prove it with); a role that is not a superuser must not be able to use it to make an extension past the registry.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql make_node);
use KingresExtTest qw(ext_cluster err_of ext_at reg_row fixtures_conf);

my @nodes = ext_cluster('tr', 2);
my ($n1, $n2) = @nodes;
my $AT = chr(64);

# --- L1: the schema is not closed
$n1->safe_psql('postgres', q{GRANT CREATE ON SCHEMA kingres TO PUBLIC});
my $err = err_of($n1, q{CREATE EXTENSION kingres_fx_pure});
like($err, qr/ERROR:  55000: the registry of extensions cannot be trusted: the schema "kingres" is not owned by a superuser, or lets a role/, 'CREATE EXTENSION is refused while the schema kingres lets everybody create objects in it');
like($err, qr/HINT:  A superuser has to give the schema to a superuser and REVOKE CREATE/, '... with the remedy');
is(ext_at($n1, 'kingres_fx_pure'), '', '... and nothing was made');
$err = err_of($n1, q{CREATE EXTENSION pg_trgm});
like($err, qr/ERROR:  55000:/, 'an unlisted extension is refused the same way, not let through');
$n1->safe_psql('postgres', q{REVOKE CREATE ON SCHEMA kingres FROM PUBLIC});
$n1->safe_psql('postgres', q{SELECT kingres.switch_extension_on('kingres_fx_pure')});
is(join(' ', map { ext_at($_, 'kingres_fx_pure') || '-' } @nodes), join(' ', ("1.0${AT}kingres_fx_pure") x 2), 'with the schema closed again the extension is made on every node');
$n1->safe_psql('postgres', q{GRANT CREATE ON SCHEMA kingres TO PUBLIC});
$err = err_of($n1, q{ALTER EXTENSION kingres_fx_pure UPDATE TO '1.1'});
like($err, qr/ERROR:  55000:/, 'ALTER EXTENSION ... UPDATE is refused too');
$err = err_of($n1, q{DROP EXTENSION kingres_fx_pure});
unlike($err, qr/ERROR:  55000/, 'DROP EXTENSION is not blocked by it (the way to clean up)');
$n1->safe_psql('postgres', q{REVOKE CREATE ON SCHEMA kingres FROM PUBLIC});
is(err_of($n1, q{CREATE EXTENSION IF NOT EXISTS kingres_columnar}) =~ /55000/ ? 1 : 0, 0, 'the extensions of KingresDB itself are not affected');

# --- L2: the claim of another node on a node that is not part of a cluster
my $n0 = make_node('tr0', extra => fixtures_conf());
$n0->safe_psql('postgres', q{CREATE EXTENSION kingres_shard; CREATE ROLE tr_plain LOGIN; GRANT CREATE ON DATABASE postgres TO tr_plain});
is($n0->safe_psql('postgres', q{SELECT count(*) FROM kingres.local_node}), '0', 'a node with kingres_shard that is not part of a cluster');
{
	local $ENV{PGOPTIONS} = '-c kingres_shard.forwarded=on';
	my ($rc, $out, $e) = run_sql($n0, q{CREATE EXTENSION pg_trgm}, extra_params => ['-U', 'tr_plain', '-v', 'VERBOSITY=verbose']);
	like($e, qr/ERROR:  KE001: extension "pg_trgm" is not in the list of supported extensions/, 'a plain role that claims to be another node gets no exemption: an unlisted extension is KE001');
	($rc, $out, $e) = run_sql($n0, q{CREATE EXTENSION kingres_fx_pure VERSION '9.9'}, extra_params => ['-U', 'tr_plain', '-v', 'VERBOSITY=verbose']);
	like($e, qr/ERROR:  KE001: version "9.9"/, '... nor is a version that is not listed');
	($rc, $out, $e) = run_sql($n0, q{CREATE EXTENSION citus}, extra_params => ['-U', 'tr_plain', '-v', 'VERBOSITY=verbose']);
	like($e, qr/ERROR:  KE002:/, '... nor a refused one');
	($rc, $out, $e) = run_sql($n0, q{CREATE EXTENSION pg_trgm});
	unlike($e, qr/ERROR/, 'a superuser that claims it is exempt as before (it can do everything anyway)');
}
is(ext_at($n0, 'pg_trgm') =~ /^1./ ? 1 : 0, 1, '... and only that one made it');
$n0->safe_psql('postgres', q{DROP EXTENSION pg_trgm});

done_testing();
