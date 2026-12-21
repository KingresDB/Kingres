# contrib/kingres_ledger/t/044_restore_repair.pl
#
# Issue 105: a database restored from a dump has the capture triggers of its ledger tables (and, for
# an updatable table, its history table) but not the registry, so every write to those tables is
# refused, ledger_enable answers that the trigger or the history table exists, and DROP TRIGGER is
# refused for every role.  The supported repair is an act of a superuser who asked for it
# (kingres_ledger.allow_manual_write): the ledger triggers of a table that is NOT registered may be
# dropped, and the table is then put under the NEW chain of the restored database with ledger_enable.
#
#   A. the restored copy is stuck as before: writes refused, ledger_enable refused, DROP TRIGGER refused
#   B. the release is refused for a registered table, a history table of a registered table, a
#      superuser without the setting, and a role that is not a superuser
#   C. with the setting a superuser drops the triggers of the restored tables; the history table is
#      then an ordinary table that can be renamed; ledger_enable puts both tables under the new chain
#   D. the repaired copy is a new ledger: verify is clean, the chain is not the source's, a digest of
#      the source does not verify on it, the capture works, and the registered tables are protected again
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use IPC::Run;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

my $node = PostgreSQL::Test::Cluster->new('rr');
$node->init;
$node->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_ledger'\nkingres_ledger.block_interval = 0\n");
$node->start;

sub run_sql
{
	my ($db, $sql, @extra) = @_;
	my ($stdout, $stderr);
	my $rc = $node->psql($db, $sql, stdout => \$stdout, stderr => \$stderr, extra_params => [@extra], timeout => 60);
	return ($rc, $stdout, $stderr);
}

$node->safe_psql('postgres', 'CREATE DATABASE app');
$node->safe_psql('app', q(
	CREATE EXTENSION kingres_ledger;
	CREATE SCHEMA s;
	CREATE TABLE s.accounts (id int PRIMARY KEY, name text);
	CREATE TABLE s.notes (id int PRIMARY KEY, body text);
	SELECT kingres.ledger_enable('s.accounts');
	SELECT kingres.ledger_enable('s.notes', 'updatable');
	INSERT INTO s.accounts VALUES (1, 'alice'), (2, 'bob');
	INSERT INTO s.notes VALUES (1, 'first');
	UPDATE s.notes SET body = 'second';
	SELECT kingres.ledger_build_block();
));
my $digest = $node->safe_psql('app', 'SELECT kingres.ledger_generate_digest()');
my $chain = $node->safe_psql('app', q(SELECT encode(chain_id, 'hex') FROM kingres.ledger_chain));

my $dump = $node->basedir . '/app.sql';
command_ok([ 'pg_dump', '--no-sync', '-f', $dump, '-d', $node->connstr('app') ], 'pg_dump works');
$node->safe_psql('postgres', 'CREATE DATABASE restored');
my ($out, $err);
ok(IPC::Run::run([ 'psql', '-X', '-q', '-v', 'ON_ERROR_STOP=1', '-d', $node->connstr('restored'), '-f', $dump ],
		'>', \$out, '2>', \$err), 'the dump restores') or diag($err);

#--------------------------------------------------------------------------
# A. stuck
#--------------------------------------------------------------------------
$node->safe_psql('postgres', q(CREATE ROLE plain LOGIN));
my ($rc, $o, $e) = run_sql('restored', q(INSERT INTO s.accounts VALUES (9, 'x')));
isnt($rc, 0, 'A: a write to a restored table is refused');
like($e, qr/not under ledger control/, 'A: ... as not under ledger control');
($rc, $o, $e) = run_sql('restored', q(SELECT kingres.ledger_enable('s.accounts')));
isnt($rc, 0, 'A: ledger_enable is refused on the restored append-only table');
($rc, $o, $e) = run_sql('restored', q(SELECT kingres.ledger_enable('s.notes', 'updatable')));
like($e, qr/already exists/, 'A: ledger_enable is refused on the restored updatable table (history table)');
($rc, $o, $e) = run_sql('restored', q(DROP TRIGGER kingres_ledger_capture ON s.accounts));
like($e, qr/it is a ledger table/, 'A: DROP TRIGGER is refused to a superuser without the setting');
# the restored history table is not registered, so it is not protected: a superuser (its owner here) can drop its triggers without the setting (L4 of the review)
($rc, $o, $e) = run_sql('restored', q(BEGIN; DROP TRIGGER kingres_ledger_block_modify ON s.notes_ledger_history; DROP TRIGGER kingres_ledger_block_insert ON s.notes_ledger_history; ROLLBACK;));
is($rc, 0, 'A: the triggers of the restored history table can be dropped by its owner without the setting') or diag($e);
($rc, $o, $e) = run_sql('restored', q(DROP TRIGGER kingres_ledger_block_modify ON s.notes_ledger_history), '-U', 'plain');
isnt($rc, 0, 'A: a role that does not own the restored history table cannot');

#--------------------------------------------------------------------------
# B. what the release does not allow
#--------------------------------------------------------------------------
($rc, $o, $e) = run_sql('app', q(SET kingres_ledger.allow_manual_write = on; DROP TRIGGER kingres_ledger_capture ON s.accounts));
like($e, qr/it is a ledger table/, 'B: a registered table keeps its trigger, with the setting on');
($rc, $o, $e) = run_sql('app', q(SET kingres_ledger.allow_manual_write = on; DROP TRIGGER kingres_ledger_block_modify ON s.notes_ledger_history));
like($e, qr/cannot drop a trigger|part of the ledger/, 'B: the history table of a registered table keeps its triggers');
($rc, $o, $e) = run_sql('app', q(SET kingres_ledger.allow_manual_write = on; DROP TABLE s.accounts));
isnt($rc, 0, 'B: a registered table cannot be dropped');
$node->safe_psql('restored', q(GRANT ALL ON SCHEMA s TO plain; GRANT ALL ON ALL TABLES IN SCHEMA s TO plain));
($rc, $o, $e) = run_sql('restored', q(SET kingres_ledger.allow_manual_write = on; DROP TRIGGER kingres_ledger_capture ON s.accounts), '-U', 'plain');
isnt($rc, 0, 'B: a role that is not a superuser cannot release the table');
($rc, $o, $e) = run_sql('restored', q(SET kingres_ledger.allow_manual_write = on; SET ROLE plain; DROP TRIGGER kingres_ledger_capture ON s.accounts));
isnt($rc, 0, 'B: a superuser acting as another role cannot release the table');
is($node->safe_psql('restored', q(SELECT count(*) FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid WHERE c.relnamespace = 's'::regnamespace AND g.tgname LIKE 'kingres_ledger%' AND NOT g.tgisinternal)), '8',
	'B: no trigger was dropped by the refused attempts');

#--------------------------------------------------------------------------
# C. the repair
#--------------------------------------------------------------------------
($rc, $o, $e) = run_sql('restored', q(
	SET kingres_ledger.allow_manual_write = on;
	DROP TRIGGER kingres_ledger_capture ON s.accounts;
	DROP TRIGGER kingres_ledger_block_modify ON s.accounts;
	DROP TRIGGER kingres_ledger_block_truncate ON s.accounts;
	DROP TRIGGER kingres_ledger_capture ON s.notes;
	DROP TRIGGER kingres_ledger_block_truncate ON s.notes;
	DROP TRIGGER kingres_ledger_block_modify ON s.notes_ledger_history;
	DROP TRIGGER kingres_ledger_block_truncate ON s.notes_ledger_history;
	DROP TRIGGER kingres_ledger_block_insert ON s.notes_ledger_history;
	ALTER TABLE s.notes_ledger_history RENAME TO notes_restored_history;
));
is($rc, 0, 'C: a superuser with the setting drops the ledger triggers of the restored tables') or diag($e);
is($node->safe_psql('restored', q(SELECT count(*) FROM pg_trigger g JOIN pg_class c ON c.oid = g.tgrelid WHERE c.relnamespace = 's'::regnamespace AND g.tgname LIKE 'kingres_ledger%' AND NOT g.tgisinternal)), '0',
	'C: no ledger trigger is left on the restored tables');
($rc, $o, $e) = run_sql('restored', q(
	SELECT kingres.ledger_enable('s.accounts');
	SELECT kingres.ledger_enable('s.notes', 'updatable');
));
is($rc, 0, 'C: ledger_enable puts the restored tables under the new chain') or diag($e);

#--------------------------------------------------------------------------
# D. a new ledger
#--------------------------------------------------------------------------
is($node->safe_psql('restored', 'SELECT count(*) FROM kingres.ledger_verify()'), '0', 'D: the repaired copy verifies');
isnt($node->safe_psql('restored', q(SELECT encode(chain_id, 'hex') FROM kingres.ledger_chain)), $chain,
	'D: its chain is not the chain of the source');
is($node->safe_psql('restored', 'SELECT count(*) FROM s.accounts'), '2', 'D: the rows are there');
($rc, $o, $e) = run_sql('restored', q(INSERT INTO s.accounts VALUES (3, 'carol'); UPDATE s.notes SET body = 'third'));
is($rc, 0, 'D: the capture works again') or diag($e);
is($node->safe_psql('restored', q(SELECT kingres.ledger_build_block() IS NOT NULL)), 't', 'D: blocks are built');
is($node->safe_psql('restored', 'SELECT count(*) FROM kingres.ledger_verify()'), '0', 'D: and the copy still verifies');
($rc, $o, $e) = run_sql('restored', qq(SELECT kingres.ledger_verify_digest('$digest'::jsonb)));
ok($rc != 0 || $o ne 't', 'D: a digest of the source does not verify on the copy');
($rc, $o, $e) = run_sql('restored', q(SET kingres_ledger.allow_manual_write = on; DROP TRIGGER kingres_ledger_capture ON s.accounts));
like($e, qr/it is a ledger table/, 'D: the repaired table is protected again, with the setting on');

$node->stop;
done_testing();
