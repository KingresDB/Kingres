# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/316_contrib_set.pl: the contrib modules that the owner approved on 2026-11-28 are in the registry (design/extension-management-phase15.md, "Candidates"):
# every one of them that the installation has is made, from the statement, at its default version, on every node,
# works there, and is dropped again; earthdistance brings cube first; postgres_fdw, dblink, pg_repack and pg_ivm are refused (KE002); the modules that the owner
# did not approve are not listed (KE001).  The real registry is used, no fixture entry.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use KingresShardTest qw(run_sql make_cluster);
use KingresExtTest qw(err_of ext_at reg_row);

my @nodes = make_cluster('cs', 3);
my ($n1, $n2, $n3) = @nodes;

sub problems
{
	return $n1->safe_psql('postgres', q{SELECT coalesce(string_agg(check_name || ':' || node_id, ' ' ORDER BY check_name, node_id), '') FROM kingres.check_cluster()});
}

# the modules of the installation: the approved ones that this installation has (uuid-ossp needs libuuid, which the development installations lack)
my $avail = $n1->safe_psql('postgres', q{SELECT string_agg(name, ' ' ORDER BY name) FROM pg_available_extensions});
my %have = map { $_ => 1 } split(/ /, $avail);

my @every = qw(pgcrypto uuid-ossp citext hstore pg_trgm btree_gin btree_gist fuzzystrmatch unaccent intarray ltree cube isn seg tablefunc bloom
  tsm_system_rows tsm_system_time dict_int);
# per-node placement: lo (large objects belong to one node) and the administration tools
my @tools = qw(lo amcheck pgstattuple pg_buffercache pg_visibility pg_prewarm);

is(problems(), '', 'a new cluster has no problem');

my $made = 0;
foreach my $name (@every)
{
	unless ($have{$name}) { diag("$name is not built in this installation: not tried"); next; }
	my $err = err_of($n1, qq{CREATE EXTENSION "$name"});
	unlike($err, qr/ERROR/, "CREATE EXTENSION $name is accepted");
	my @at = map { ext_at($_, $name) } @nodes;
	my $same = (grep { $_ ne $at[0] } @at) ? 0 : 1;
	ok($same && $at[0] ne '', "$name is on every node at one version ($at[0])");
	is(reg_row($n3, $name) =~ /:managed$/ ? 1 : 0, 1, "$name: the other nodes have its row, managed");
	$made++;
}
cmp_ok($made, '>=', 17, 'at least seventeen of the twenty every-node modules were tried');
is(problems(), '', 'check_cluster has nothing to say with all of them on');

# they work on a node that did not run the statement
is($n3->safe_psql('postgres', q{SELECT similarity('word', 'word')}), '1', 'pg_trgm works on the third node');
is($n3->safe_psql('postgres', q{SELECT encode(digest('a', 'sha256'), 'hex')}),
	'ca978112ca1bbdcafac231b39a23dc4da786eff8147c4e72b9807785afee48bb', 'pgcrypto works on the third node');
is($n2->safe_psql('postgres', q{SELECT 'a=>1'::hstore -> 'a'}), '1', 'hstore works on the second node');
is($n2->safe_psql('postgres', q{SELECT 'ABC'::citext = 'abc'}), 't', 'citext works on the second node');

# an index method and a table of them: a distributed table with a trigram index, the index is on every bucket
$n1->safe_psql('postgres', q{CREATE TABLE docs (id int PRIMARY KEY, body text); SELECT kingres.create_distributed_table('docs', 'id'); CREATE INDEX docs_body ON docs USING gin (body gin_trgm_ops);
	INSERT INTO docs SELECT g, 'text number ' || g FROM generate_series(1, 200) g});
is($n3->safe_psql('postgres', q{SELECT count(*) FROM docs WHERE body % 'text number 7'}) > 0 ? 1 : 0, 1, 'a trigram search over a distributed table answers');
$n1->safe_psql('postgres', q{DROP TABLE docs});

# an access method of an extension on a table that already has the index when the table is made distributed or reference: the entry lists it (accessMethods), so the
# table rule does not refuse it (KE005), and the index is made on every bucket
SKIP:
{
	skip 'bloom is not installed here', 4 unless $have{bloom} && ext_at($n1, 'bloom') ne '';
	$n1->safe_psql('postgres', q{CREATE TABLE bl (id int PRIMARY KEY, a int, b int); INSERT INTO bl SELECT g, g % 10, g % 7 FROM generate_series(1, 200) g; CREATE INDEX bl_bloom ON bl USING bloom (a, b);
		CREATE TABLE bl_ref (id int PRIMARY KEY, a int, b int); INSERT INTO bl_ref SELECT * FROM bl WHERE id <= 30; CREATE INDEX bl_ref_bloom ON bl_ref USING bloom (a, b)});
	is(err_of($n1, q{SELECT kingres.create_distributed_table('bl', 'id')}), '', 'a table that has a bloom index can be made distributed');
	is($n3->safe_psql('postgres', q{SELECT count(*) FROM bl WHERE a = 3 AND b = 3}), $n1->safe_psql('postgres', q{SELECT count(*) FROM generate_series(1, 200) g WHERE g % 10 = 3 AND g % 7 = 3}), '... and a query over it answers');
	is(err_of($n1, q{SELECT kingres.create_reference_table('bl_ref')}), '', 'the same for a reference table');
	is(join(' ', map { $_->safe_psql('postgres', q{SELECT count(*) FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid JOIN pg_am am ON am.oid = c.relam WHERE am.amname = 'bloom' AND i.indrelid = 'bl_ref'::regclass}) } ($n1, $n2, $n3)), '1 1 1', '... with the index on every node');
	$n1->safe_psql('postgres', q{DROP TABLE bl; DROP TABLE bl_ref});
}

# earthdistance needs cube: CASCADE makes both, the required one first
$n1->safe_psql('postgres', q{DROP EXTENSION cube}) if $have{cube} && ext_at($n1, 'cube') ne '' && ext_at($n1, 'earthdistance') eq '';
if ($have{earthdistance})
{
	my $err = err_of($n1, q{CREATE EXTENSION earthdistance CASCADE});
	unlike($err, qr/ERROR/, 'CREATE EXTENSION earthdistance CASCADE is accepted');
	is(join(' ', map { ext_at($_, 'earthdistance') ne '' && ext_at($_, 'cube') ne '' ? 'both' : 'no' } @nodes), 'both both both', 'earthdistance and cube are on every node');
}

# the administration tools: per-node placement, a copy on every node that reads that node only
foreach my $name (@tools)
{
	next unless $have{$name};
	my $err = err_of($n1, qq{CREATE EXTENSION "$name"});
	unlike($err, qr/ERROR/, "CREATE EXTENSION $name is accepted");
	my @at = map { ext_at($_, $name) } @nodes;
	ok($at[0] ne '' && !(grep { $_ ne $at[0] } @at), "$name is on every node at one version");
	is(reg_row($n2, $name) =~ /:managed$/ ? 1 : 0, 1, "$name: the other nodes have its row, managed");
}
is(problems(), '', 'check_cluster has nothing to say with the tools on');

# drop them all again, on every node
foreach my $name (reverse(@tools), 'earthdistance', reverse(@every))
{
	next unless $have{$name};
	next if ext_at($n1, $name) eq '';
	my $err = err_of($n1, qq{DROP EXTENSION "$name"});
	unlike($err, qr/ERROR/, "DROP EXTENSION $name is accepted");
}
is(join('', map { ext_at($_, 'pg_trgm') . ext_at($_, 'pgcrypto') . reg_row($_, 'pg_trgm') } @nodes), '', 'the modules and their rows are gone from every node');
is(problems(), '', 'check_cluster is clean again');

# the four refused entries: KE002, nothing is made, and the escape hatch does not let them through
foreach my $name (qw(postgres_fdw dblink))
{
	my $err = err_of($n1, qq{CREATE EXTENSION $name});
	like($err, qr/ERROR:  KE002: extension "$name" is not supported: /, "$name is refused (KE002)");
	is(ext_at($n1, $name), '', '... and nothing was made');
	$err = err_of($n1, "SET kingres_shard.allow_unlisted_extensions = on;\nCREATE EXTENSION $name");
	like($err, qr/KE002/, "$name is refused also when unlisted extensions are allowed");
}
foreach my $name (qw(pg_repack pg_ivm))
{
	my $err = err_of($n1, qq{SELECT kingres.switch_extension_on('$name')});
	like($err, qr/KE002/, "$name is refused (KE002) by the registry");
}
is($n1->safe_psql('postgres', q{SELECT string_agg(name, ',' ORDER BY name) FROM kingres.supported_extensions WHERE status = 'refused' AND name IN ('postgres_fdw', 'dblink', 'pg_repack', 'pg_ivm')}),
	'dblink,pg_ivm,pg_repack,postgres_fdw', 'the view lists the four as refused');

# not listed on purpose: KE001
foreach my $name (qw(file_fdw adminpack pageinspect pg_surgery refint autoinc insert_username moddatetime tcn))
{
	next unless $have{$name};
	my $err = err_of($n1, qq{CREATE EXTENSION $name});
	like($err, qr/ERROR:  KE001: extension "$name" is not in the list of supported extensions/, "$name is not listed (KE001)");
}

done_testing();
