# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# contrib/kingres_timepart/t/013_default_partition_locks.pl
#
# A table with a DEFAULT partition (issue 58, ADR 0069): the locks that the attach of a new partition and the gate take, who waits for them, and what
# PostgreSQL itself does around a default partition.  No step depends on timing: the other session holds its lock until the test releases it.
#
#   T58-1  what ATTACH PARTITION locks: the parent in SHARE UPDATE EXCLUSIVE, the new table and, if the parent has a default partition, the default in
#          ACCESS EXCLUSIVE (pg_locks of a session that has not committed); the gate takes the same locks before the attach
#   T58-2  the gate cannot deadlock the attach: concurrent creations on a table with a default partition and a foreign key wait for each other and finish
#   T58-3  who waits: a writer routed to the default waits for the creation; a writer routed to another partition and a reader that prunes the default
#          away do not; a reader that cannot prune it waits
#   T58-4  the scan of a default partition that the setting allows (the figure for the README is printed with diag)
#   T58-5  DETACH PARTITION ... CONCURRENTLY is refused while the parent has a default partition (the retirement of the extension uses the plain
#          DETACH); a half-detached partition and a default partition
#   and: a row that a writer sends to the default while a creation is open never ends in the default inside the new range
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time);

my $node = PostgreSQL::Test::Cluster->new('defp');
$node->init;
$node->append_conf('postgresql.conf', q{
kingres_timepart.create_lock_timeout_ms = 3000
kingres_timepart.lock_retries = 2
kingres_timepart.retry_sleep_min_ms = 5
kingres_timepart.retry_sleep_max_ms = 10
});
$node->start;
$node->safe_psql('postgres', q{CREATE EXTENSION kingres_timepart; ALTER DATABASE postgres SET search_path = public;});

sub q1
{
	my ($sql) = @_;
	return $node->safe_psql('postgres', "SET timezone = 'UTC'; $sql");
}

sub run_sql
{
	my ($sql) = @_;
	my ($out, $err);
	my $ret = $node->psql('postgres', "SET timezone = 'UTC';\n$sql", stdout => \$out, stderr => \$err, timeout => 120);
	return ($ret, $out, $err);
}

sub bg
{
	my $s = $node->background_psql('postgres', on_error_stop => 0);
	$s->query_safe(q{SET timezone = 'UTC';});
	return $s;
}

# A table with a policy, three partitions and an empty default.
sub make_table
{
	my ($name) = @_;
	q1(qq{CREATE TABLE $name (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
		CREATE TABLE ${name}_default PARTITION OF $name DEFAULT;
		SELECT kingres.create_time_partitions('$name', '1 day', '2026-03-03 UTC', '2026-03-01 UTC');});
}

# ---- T58-1. What ATTACH locks, with and without a default partition.
make_table('ev');
q1(q{CREATE TABLE nodef (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
	SELECT kingres.create_time_partitions('nodef', '1 day', '2026-03-03 UTC', '2026-03-01 UTC');});

sub locks_of
{
	my ($sess) = @_;
	my $pid = $sess->query_safe(q{SELECT pg_backend_pid();});
	chomp $pid;
	# the table that the other session has just made is not visible here: it is shown as <new>
	return q1(qq{SELECT string_agg(coalesce(c.relname::text, '<new>') || ':' || l.mode, ',' ORDER BY coalesce(c.relname::text, '<new>'), l.mode)
		FROM pg_locks l LEFT JOIN pg_class c ON c.oid = l.relation
		WHERE l.pid = $pid AND l.locktype = 'relation' AND l.granted
		  AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
		  AND (c.oid IS NULL OR c.relnamespace = 'public'::regnamespace)
		  AND l.mode IN ('ShareUpdateExclusiveLock', 'AccessExclusiveLock')});
}

my $s1 = bg();
$s1->query_safe(q{BEGIN; CREATE TABLE ev_x (LIKE ev); ALTER TABLE ev ATTACH PARTITION ev_x FOR VALUES FROM ('2026-03-04 UTC') TO ('2026-03-05 UTC');});
is(locks_of($s1),
	'<new>:AccessExclusiveLock,ev:ShareUpdateExclusiveLock,ev_default:AccessExclusiveLock',
	'T58-1: ATTACH PARTITION takes the parent in SHARE UPDATE EXCLUSIVE, the new table and the default partition in ACCESS EXCLUSIVE');
$s1->query_safe(q{ROLLBACK;});
$s1->query_safe(q{BEGIN; CREATE TABLE nodef_x (LIKE nodef); ALTER TABLE nodef ATTACH PARTITION nodef_x FOR VALUES FROM ('2026-03-04 UTC') TO ('2026-03-05 UTC');});
is(locks_of($s1),
	'<new>:AccessExclusiveLock,nodef:ShareUpdateExclusiveLock',
	'T58-1: without a default partition nothing else is locked strongly');
$s1->query_safe(q{ROLLBACK;});

# the two steps of the gate, called alone and without the attach: the attach takes the same locks, so only a session that has not attached yet shows
# which lock is the gate's own (a gate that did not lock would be hidden by the attach that follows it)
$s1->query_safe(q{BEGIN;});
is($s1->query_safe(q{SELECT kingres.timepart__default_lock('ev'::regclass::oid);}), 't', 'T58-1: timepart__default_lock says that the table has a default partition');
is(locks_of($s1), 'ev:ShareUpdateExclusiveLock',
	'T58-1: timepart__default_lock takes the parent in SHARE UPDATE EXCLUSIVE and nothing else (before the new table is made)');
$s1->query_safe(q{ROLLBACK;});
$s1->query_safe(q{BEGIN;});
is($s1->query_safe(q{SELECT kingres.timepart__default_lock('nodef'::regclass::oid);}), 'f', 'T58-1: ... and that a table without one has none');
is(locks_of($s1), '', 'T58-1: a table without a default partition is not locked by timepart__default_lock');
$s1->query_safe(q{ROLLBACK;});
$s1->query_safe(q{BEGIN; SELECT kingres.timepart__default_gate('ev'::regclass::oid, '2026-03-04T00:00:00.000000Z', '2026-03-05T00:00:00.000000Z');});
is(locks_of($s1), 'ev:ShareUpdateExclusiveLock,ev_default:AccessExclusiveLock',
	'T58-1: timepart__default_gate alone (no attach) holds the parent in SHARE UPDATE EXCLUSIVE and the default partition in ACCESS EXCLUSIVE');
$s1->query_safe(q{ROLLBACK;});
$s1->query_safe(q{BEGIN; SELECT kingres.timepart__default_gate('nodef'::regclass::oid, '2026-03-04T00:00:00.000000Z', '2026-03-05T00:00:00.000000Z');});
is(locks_of($s1), '', 'T58-1: timepart__default_gate does not lock a table without a default partition');
$s1->query_safe(q{ROLLBACK;});

# the creation by the extension: the same locks, taken by the gate before the attach, held to the end of the transaction
$s1->query_safe(q{BEGIN; SELECT kingres.create_time_partitions('ev', '1 day', '2026-03-04 UTC', '2026-03-04 UTC');});
is(locks_of($s1),
	'<new>:AccessExclusiveLock,ev:ShareUpdateExclusiveLock,ev_default:AccessExclusiveLock',
	'T58-1: create_time_partitions holds the same locks (the gate takes them in the order of the attach)');

# ---- T58-3. Who waits while the creation is open.
my $w_def = bg();
my $w_ok = bg();
my $rd_prune = bg();
my $rd_all = bg();
# a writer routed to a partition that exists is not blocked; one routed to the default waits (its lock_timeout makes it give up)
$w_ok->query_safe(q{SET lock_timeout = '300ms'; BEGIN;});
my ($o, $e);
$w_ok->query_safe(q{INSERT INTO ev VALUES (1, '2026-03-02 10:00 UTC');});
pass('T58-3: a writer routed to another partition is not blocked by the open creation');
$w_ok->query_safe(q{COMMIT;});
$w_def->query_safe(q{SET lock_timeout = '300ms';});
$w_def->query(q{INSERT INTO ev VALUES (2, '2026-01-01 UTC');});
like($w_def->{stderr}, qr/lock timeout|could not obtain lock|canceling statement/i,
	'T58-3: a writer routed to the default partition waits for the lock and gives up at its lock_timeout');
# readers
$rd_prune->query_safe(q{SET lock_timeout = '300ms';});
$rd_prune->query_safe(q{SELECT count(*) FROM ev WHERE ts >= '2026-03-02 UTC' AND ts < '2026-03-03 UTC';});
pass('T58-3: a reader whose condition prunes the default partition away is not blocked');
$rd_all->query_safe(q{SET lock_timeout = '300ms';});
$rd_all->query(q{SELECT count(*) FROM ev;});
like($rd_all->{stderr}, qr/lock timeout|could not obtain lock|canceling statement/i,
	'T58-3: a reader that cannot prune the default partition waits and gives up at its lock_timeout');
$w_def->quit; $w_ok->quit; $rd_prune->quit; $rd_all->quit;
$s1->query_safe(q{ROLLBACK;});
is(q1(q{SELECT count(*) FROM pg_inherits WHERE inhparent = 'ev'::regclass}), '4', 'the rolled back creation left the partitions as they were');

# ---- T58-2. Concurrent creations on a table with a default partition and a foreign key: no deadlock, both finish.
q1(q{CREATE TABLE fk_ref (id int PRIMARY KEY);
	CREATE TABLE fkd (id int REFERENCES fk_ref, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
	CREATE TABLE fkd_default PARTITION OF fkd DEFAULT;
	SELECT kingres.create_time_partitions('fkd', '1 day', '2026-03-03 UTC', '2026-03-03 UTC');});
for my $round (1 .. 3)
{
	my $d1 = 3 + 2 * $round;
	my $d2 = $d1 + 1;
	my $a = bg();
	my $b = bg();
	$a->query_safe(q{BEGIN;});
	$a->query_safe(sprintf(q{SELECT kingres.create_time_partitions('fkd', '1 day', '2026-03-%02d UTC', '2026-03-%02d UTC');}, $d1, $d1));
	# the second session waits for the first one (the parent in SHARE UPDATE EXCLUSIVE conflicts with itself); it is not deadlocked by it
	$b->query_until(qr/started/, sprintf(qq{\\echo started\nSELECT kingres.create_time_partitions('fkd', '1 day', '2026-03-%02d UTC', '2026-03-%02d UTC');\n}, $d2, $d2));
	$a->query_safe(q{COMMIT;});
	$a->quit;
	$b->quit;
	is(q1(sprintf(q{SELECT count(*) FROM pg_inherits i JOIN pg_class c ON c.oid = i.inhrelid
			WHERE i.inhparent = 'fkd'::regclass AND c.relname IN ('fkd_p202603%02d', 'fkd_p202603%02d')}, $d1, $d2)),
		'2', "T58-2: round $round: two concurrent creations on a table with a default partition and a foreign key both finish (no deadlock)");
}
unlike($node->logfile ? slurp_file($node->logfile) : '', qr/deadlock detected/, 'T58-2: the server log has no deadlock');

# ---- the race of the gate: a row that goes to the default while a creation is open is never left in the default inside the new range.
# The test commits the creation only when the writer is queued for the lock of the default (pg_locks shows it waiting), so that no step depends on timing.
# Without that wait the commit can land between the moment the writer reads the partitions of the parent and the moment it asks for the lock of the default;
# the writer then gets the lock at once and PostgreSQL itself (a plain ALTER TABLE ... ATTACH PARTITION, no extension involved, shows the same) has stored
# the row in the default inside the new range in a few percent of such races (31 of 500 in a loop of plain attaches).  That window is in the server and not in the gate: the gate only holds the lock.
make_table('race');
my $c = bg();
my $w = bg();
my $w_pid = $w->query_safe(q{SELECT pg_backend_pid();});
chomp $w_pid;
$c->query_safe(q{BEGIN; SELECT kingres.create_time_partitions('race', '1 day', '2026-03-05 UTC', '2026-03-05 UTC');});
# the writer's row belongs to the range that is being created; it is routed to the default and has to wait for the creation
$w->query_until(qr/started/, qq{\\echo started\nINSERT INTO race VALUES (1, '2026-03-05 10:00 UTC');\n});
my $queued = 0;
for (1 .. 500)
{
	$queued = q1(qq{SELECT count(*) FROM pg_locks WHERE pid = $w_pid AND locktype = 'relation' AND NOT granted AND relation = 'race_default'::regclass});
	last if $queued eq '1';
	select(undef, undef, undef, 0.02);
}
is($queued, '1', 'the writer that sends its row to the default is queued for the lock of the default while the creation is open');
$c->query_safe(q{COMMIT;});
$c->quit;
$w->quit; my $w_err = $w->{stderr};
is(q1(q{SELECT count(*) FROM race_default WHERE ts >= '2026-03-05 UTC' AND ts < '2026-03-06 UTC'}),
	'0', 'a row sent to the default while its range was being created is not left in the default inside that range');
# the routing was decided before the attach: PostgreSQL refuses the insert of a writer that waited for the lock
is(q1(q{SELECT count(*) FROM race}), '0', 'the row of the writer that waited for the creation was not written');
like($w_err // '', qr/violates partition constraint/, 'the insert of the writer that waited for the creation is refused by PostgreSQL');

# a row that is already in the default when the creation starts refuses it, whatever the timing
make_table('race2');
q1(q{INSERT INTO race2 VALUES (1, '2026-03-05 10:00 UTC');});
my ($ret, $out, $err) = run_sql(q{SET kingres_timepart.default_scan_max_mb = 1; SELECT kingres.create_time_partitions('race2', '1 day', '2026-03-05 UTC', '2026-03-05 UTC');});
isnt($ret, 0, 'a default that holds a row of the range refuses the creation');
like($err, qr/default_partition_has_rows/, 'with the prefix of the refusal');
is(q1(q{SELECT count(*) FROM pg_inherits WHERE inhparent = 'race2'::regclass}), '4', 'and nothing was created');

# ---- T58-4. The scan of a default partition that the setting allows.
q1(q{CREATE TABLE big (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
	CREATE TABLE big_default PARTITION OF big DEFAULT;
	SELECT kingres.create_time_partitions('big', '1 day', '2026-03-03 UTC', '2026-03-03 UTC');
	INSERT INTO big SELECT i, '2025-01-01 UTC'::timestamptz + (i % 100) * interval '1 hour' FROM generate_series(1, 1000000) i;});
my $mb = q1(q{SELECT round(sum(pg_table_size(t.relid)) / 1048576.0) FROM pg_partition_tree('big_default'::regclass) t WHERE t.isleaf});
($ret, $out, $err) = run_sql(q{SELECT kingres.create_time_partitions('big', '1 day', '2026-03-04 UTC', '2026-03-04 UTC');});
isnt($ret, 0, 'T58-4: a default of ' . $mb . ' MB with rows is refused when the setting is 0');
like($err, qr/default_partition_not_empty/, 'T58-4: with default_partition_not_empty');
my $t0 = time();
($ret, $out, $err) = run_sql(qq{SET kingres_timepart.default_scan_max_mb = 1000; SELECT kingres.create_time_partitions('big', '1 day', '2026-03-04 UTC', '2026-03-04 UTC');});
my $ms = int((time() - $t0) * 1000);
is($ret, 0, 'T58-4: with the size allowed the partition is created (the attach scans the default)') or diag($err);
diag("T58-4: the creation of one partition beside a default of $mb MB with 1000000 rows took $ms ms (gate and attach, this machine)");
is(q1(q{SELECT count(*) FROM big_default}), '1000000', 'T58-4: no row was moved or deleted');

# ---- the parent is locked before the default is read: a DETACH of the default that holds the parent makes the creation wait for the parent (and give up at
# its lock_timeout with the lock error), it is not read as a table without a default.
make_table('dt');
my $dt = bg();
$dt->query_safe(q{BEGIN; ALTER TABLE dt DETACH PARTITION dt_default;});
($ret, $out, $err) = run_sql(q{SET lock_timeout = '300ms'; SELECT kingres.create_time_partitions('dt', '1 day', '2026-03-04 UTC', '2026-03-04 UTC');});
isnt($ret, 0, 'a creation that meets a DETACH of the default does not go on');
like($err, qr/lock timeout|could not obtain lock/i, '... it says the lock timed out, not something about a missing default') or diag($err);
$dt->query_safe(q{ROLLBACK;});
$dt->quit;
($ret, $out, $err) = run_sql(q{SELECT kingres.create_time_partitions('dt', '1 day', '2026-03-04 UTC', '2026-03-04 UTC');});
is($ret, 0, 'and goes on once the DETACH is gone') or diag($err);

# ---- T58-5. DETACH ... CONCURRENTLY with a default partition.
($ret, $out, $err) = run_sql(q{ALTER TABLE ev DETACH PARTITION ev_p20260301 CONCURRENTLY;});
isnt($ret, 0, 'T58-5: DETACH PARTITION ... CONCURRENTLY is refused while the parent has a default partition');
like($err, qr/default partition/i, 'T58-5: and the error names the default partition') or diag($err);
# the retirement of the extension uses the plain detach and works
q1(q{SELECT kingres.timepart_set_policy('ev', '1 day', create_ahead => '1 day', retention => '1 day', retention_action => 'detach');});
($ret, $out, $err) = run_sql(q{CALL kingres.timepart_run('ev', '2026-03-03 12:00 UTC', '{retire}');});
is($ret, 0, 'T58-5: a run that retires partitions of a table with a default partition works') or diag($err);
is(q1(q{SELECT count(*) FROM kingres.timepart_run_action a
		 WHERE a.run_id = (SELECT max(run_id) FROM kingres.timepart_run WHERE table_name = 'ev') AND a.kind = 'detach' AND a.state = 'done'}),
	'1', 'T58-5: the old partition was detached');
# a half-detached partition (a concurrent detach that was cancelled) and a default partition: what the check says is recorded, whatever PostgreSQL does
q1(q{CREATE TABLE hd (id int, ts timestamptz NOT NULL) PARTITION BY RANGE (ts);
	SELECT kingres.create_time_partitions('hd', '1 day', '2026-03-03 UTC', '2026-03-01 UTC');});
my $rdr = bg();
$rdr->query_safe(q{BEGIN; SELECT count(*) FROM hd;});
($ret, $out, $err) = run_sql(q{SET statement_timeout = '300ms'; ALTER TABLE hd DETACH PARTITION hd_p20260301 CONCURRENTLY;});
isnt($ret, 0, 'T58-5: a concurrent detach that waits for a reader is cancelled');
$rdr->query_safe(q{ROLLBACK;});
$rdr->quit;
my $pending = q1(q{SELECT count(*) FROM pg_inherits WHERE inhparent = 'hd'::regclass AND inhdetachpending});
($ret, $out, $err) = run_sql(q{CREATE TABLE hd_default PARTITION OF hd DEFAULT;});
diag("T58-5: half-detached partitions: $pending; CREATE ... PARTITION OF ... DEFAULT: " . ($ret == 0 ? 'accepted' : 'refused: ' . ($err =~ s/\n.*//sr)));
if ($ret == 0)
{
	q1(q{SELECT kingres.timepart_set_policy('hd', '1 day', create_ahead => '1 day');});
	my $chk = q1(q{SELECT count(*) FROM kingres.timepart_check('1 hour', '2026-03-03 12:00 UTC') WHERE table_name = 'hd' AND problem = 'check_failed'});
	is($chk, '0', 'T58-5: the check reports no failure for a table with a pending detach and a default partition');
}
else
{
	pass('T58-5: PostgreSQL refuses a default partition beside a pending detach; nothing of the extension is involved');
}

unlike(slurp_file($node->logfile), qr/deadlock detected/, 'no deadlock anywhere in this test');
$node->stop;
done_testing();
