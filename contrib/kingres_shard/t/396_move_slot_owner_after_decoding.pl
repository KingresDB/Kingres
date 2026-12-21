# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# GitHub issue 103.  Every bucket move makes its logical slot with kingres.internal_create_move_slot, a
# PL/pgSQL function that runs SELECT pg_create_logical_replication_slot().  While the slot is made,
# logical decoding meets transactions that commit with catalog changes before the snapshot is
# consistent, and replays their invalidations in a subtransaction ("replay",
# ReorderBufferImmediateInvalidation).  PostgreSQL 18 does not give CurrentResourceOwner back after that
# subtransaction, so the statement that called the slot function ended with "snapshot reference ... is not
# owned by resource owner TopTransaction" and the move failed.  kingres_shard restores the owner when a
# statement returns.  This test makes slots while other sessions commit catalog changes and requires
# every call to succeed.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(make_cluster);

my ($n1) = make_cluster('so', 1, logical => 1);

my @churn;
for my $c (1 .. 3)
{
	my $h = $n1->background_psql('postgres', on_error_stop => 0);
	$h->query_until(qr/churn_started/,
		"\\echo churn_started\n"
		  . "DO \$\$ BEGIN FOR i IN 1..4000 LOOP "
		  . "EXECUTE format('CREATE TABLE public.churn_${c}_%s (a int)', i); "
		  . "EXECUTE format('DROP TABLE public.churn_${c}_%s', i); COMMIT; END LOOP; END \$\$;\n");
	push @churn, $h;
}

my ($ret, $out, $err) = $n1->psql('postgres', q{
	DO $$
	BEGIN
	  FOR i IN 1..60 LOOP
	    PERFORM kingres.internal_create_move_slot('so_slot');
	    PERFORM pg_catalog.pg_drop_replication_slot('so_slot');
	  END LOOP;
	END $$;
});
is($ret, 0, 'sixty slots made while other sessions commit catalog changes') or diag($err);
unlike($err, qr/is not owned by resource owner/, 'no resource owner error');

eval { $_->quit } for @churn;
done_testing();
