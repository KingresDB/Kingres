# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co
#
# t/374_av_sender_registry.pl: the build-time registry of the senders of atomic visibility (design/phase8-atomic-visibility.md, 4.4, M5).
#
# A covered statement reads every group through the helper session that holds the validated snapshot.  The place where a fragment obtains its connection is
# the pair kingres_shard_get_conn + kingres_shard_begin_xact; the registry below lists every file that has a call of them (and of the write variant), with the
# number of calls.  A call that is not in the registry fails this test: whoever adds one decides whether it is a READ of a covered statement (it must then go
# through kingres_shard_get_conn_for_read, as the two senders do) or a write, an administration call or a control call (it is listed here with a reason).
# No node is started: the test reads the sources.

use strict;
use warnings FATAL => 'all';
use FindBin;
use Test::More;

my $src = "$FindBin::RealBin/../src";

# calls of kingres_shard_get_conn( : a read of a covered statement never uses it (the two senders use kingres_shard_get_conn_for_read); the rest are writes
# (through kingres_shard_begin_write_xact), administration, failover, recovery, the term, DDL and the table lock of lock_table_everywhere (table_lock.c, a write transaction), which run outside a covered SELECT
my %get_conn = (
	'batch_sender.c' => 1, 'bucket_move.c' => 1, 'copy_routed.c' => 1, 'dist_table.c' => 3, 'ext_manage.c' => 1, 'failover.c' => 3, 'fanout.c' => 4,
	'node_admin.c' => 8, 'node_conn.c' => 2, 'rebuild.c' => 3, 'recovery.c' => 2, 'remote_scan.c' => 1, 'table_lock.c' => 1, 'term.c' => 1, 'utility.c' => 2,
);

# kingres_shard_begin_xact( : the two read senders (fragment_scan.c: the fragments of the distributed scan and its pushdown; remote_scan.c: the remote
# statement) and node_conn.c itself (the definition and kingres_shard_begin_write_xact)
my %begin_xact = ('fragment_scan.c' => 1, 'node_conn.c' => 2, 'remote_scan.c' => 1);

# kingres_shard_begin_write_xact( : the writes
my %begin_write = (
	'batch_sender.c' => 1, 'bucket_move.c' => 1, 'copy_routed.c' => 1, 'dist_table.c' => 3, 'ext_manage.c' => 1, 'failover.c' => 3, 'fanout.c' => 3,
	'node_admin.c' => 5, 'node_conn.c' => 1, 'rebuild.c' => 3, 'table_lock.c' => 1, 'utility.c' => 1,
);

# kingres_shard_get_conn_for_read( : the two senders and the definition
my %for_read = ('fragment_scan.c' => 1, 'node_conn.c' => 1, 'remote_scan.c' => 1);

sub count_calls
{
	my ($token) = @_;
	my %n;
	opendir(my $d, $src) or die "cannot open $src: $!";
	for my $f (sort grep { /\.c$/ } readdir($d))
	{
		open(my $fh, '<', "$src/$f") or die;
		my $in_comment = 0;
		while (my $line = <$fh>)
		{
			# a call is a line of code, not of a comment
			if ($in_comment) { $in_comment = 0 if $line =~ m{\*/}; next; }
			if ($line =~ m{^\s*/\*} && $line !~ m{\*/}) { $in_comment = 1; next; }
			next if $line =~ m{^\s*(/\*|\*|//)};
			$n{$f}++ if $line =~ /\b\Q$token\E\(/;
		}
		close $fh;
	}
	closedir $d;
	return \%n;
}

for my $t ([ 'kingres_shard_get_conn', \%get_conn ], [ 'kingres_shard_begin_xact', \%begin_xact ], [ 'kingres_shard_begin_write_xact', \%begin_write ],
	[ 'kingres_shard_get_conn_for_read', \%for_read ])
{
	my ($token, $want) = @$t;
	my $have = count_calls($token);
	is_deeply($have, $want, "the calls of $token are the registered ones");
	for my $f (sort keys %$have)
	{
		diag("$token: $f has $have->{$f} call(s), the registry says " . ($want->{$f} // 0) . ": decide whether it is a covered read (kingres_shard_get_conn_for_read) or not, and register it")
		  if ($want->{$f} // 0) != $have->{$f};
	}
}

# the helper role is used by the reader and nowhere else
my $role = count_calls('kingres_shard_get_conn_role');
is_deeply($role, { 'atomic_read.c' => 1, 'node_conn.c' => 3 }, 'kingres_shard_get_conn_role is called by the reader and by node_conn.c only');

done_testing();
