# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# t/387_unreachable_node_interrupts.pl
#
# Issue 102: a backend whose statement routes to a node that cannot be reached (a network partition:
# the session it already has is silent, and new connections to the node get no answer to their SYN)
# did not end its statement when statement_timeout, pg_cancel_backend or pg_terminate_backend said so,
# but after node_timeout (60 s by default).  The error was raised at once; the abort that follows it
# sends a cancel request to the node, and the loop that waited for that request called libpq's
# PQcancelPoll() again after a wait that had ended by the clock, which libpq takes for a connect that
# has succeeded and blocks in until the socket's tcp_user_timeout (node_timeout).  The abort holds
# every interrupt, so a cancel or a terminate could not act, and the wait event was empty.  A new
# session to the node was opened with PQconnectdbParams(), which no interrupt ends either.
#
# The node stands behind the forwarder of t/KsProxy.pm.  Cut: the forwarder swallows what the sessions
# that exist send and stops accepting, and the queue of its listening socket is filled, so that the
# SYN of every new connection (the connect of a session, the cancel request) is dropped.  Then
#   A. a session that has used the node (it holds a cached session to it) runs a statement that routes
#      to the node with statement_timeout = 2s: it must end a few seconds later, not after node_timeout;
#   B. the same statement is cancelled with pg_cancel_backend, and C. ended with pg_terminate_backend;
#   D. a session that has not used the node opens one (the connect is cut at connect_timeout, which is
#      longer here than the statement_timeout): the statement_timeout ends the wait;
#   E. the wait of the backend shows a wait event of its own;
# and afterwards the node is reachable again and the cluster works.

use strict;
use warnings FATAL => 'all';
use FindBin;
use lib $FindBin::RealBin;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;
use Time::HiRes qw(time sleep);
use IO::Socket::INET;
use IPC::Run ();
use KsProxy;
use KingresShardTest qw(make_node keys_of_group);

my $NODE_TIMEOUT = 20;			# what the cancel request's own socket waits for a SYN that is dropped, before the fix
my $CONNECT = 10;
my $LIMIT = 8;					# the longest that a stopped statement may take (seconds): far below node_timeout
my $conf = "kingres_shard.node_timeout = $NODE_TIMEOUT\nkingres_shard.node_connect_timeout = $CONNECT\n";
my $tmp = $PostgreSQL::Test::Utils::tmp_check;

my $n1 = make_node('ui_1', extra => $conf);
$n1->safe_psql('postgres', 'CREATE EXTENSION kingres_shard');
$n1->safe_psql('postgres', sprintf("SELECT kingres.init_cluster('%s', %d)", $n1->host, $n1->port));
my $n2 = make_node('ui_2', tcp => 1, extra => $conf);
my $proxy = KsProxy->new(backend_port => $n2->port, host => '127.0.0.1', ctl => "$tmp/proxy_ui2");
$n1->safe_psql('postgres', sprintf("SELECT kingres.add_node('127.0.0.1', %d)", $proxy->port));

$n1->safe_psql('postgres', q{
	CREATE TABLE public.ui (id int PRIMARY KEY, v int NOT NULL DEFAULT 0);
	SELECT kingres.create_distributed_table('public.ui', 'id', bucket_count => 8);
});
my ($remote) = keys_of_group($n1, 1, 1, 1);
$n1->safe_psql('postgres', "INSERT INTO public.ui VALUES ($remote, 0)");
is($n1->safe_psql('postgres', "SELECT v FROM public.ui WHERE id = $remote"), '0', 'the row is on the other node and is read');

my @fillers;

sub cut
{
	$proxy->set(swallow_all => 1, swallow_after => 0, stall_accept => 1);
	sleep 0.6;					# the forwarder sees the file
	# fill the queue of the listening socket: what is left of the connections gets no answer to its SYN
	for (1 .. 300)
	{
		my $s = IO::Socket::INET->new(PeerAddr => '127.0.0.1', PeerPort => $proxy->port, Blocking => 0);
		push @fillers, $s if $s;
	}
}

sub heal
{
	@fillers = ();
	$proxy->set(swallow_all => 0, swallow_after => '', stall_accept => 0);
	sleep 0.6;
}

# A session that has used the node (unless $warm is false), sleeps while the node is cut, then runs
# $stmt; the lines of its output carry the clock before and after.
sub start_session
{
	my ($warm, $prelude, $stmt) = @_;
	my $script = "$tmp/ui_session_" . int(rand(1e9)) . ".sql";
	open(my $h, '>', $script) or die "$script: $!";
	print $h "UPDATE public.ui SET v = v + 1 WHERE id = $remote;\n" if $warm;
	print $h "SELECT 'WARM ' || pg_backend_pid();\n";
	print $h "SELECT pg_sleep(3);\n";
	print $h "$prelude\n";
	print $h "SELECT 'T0 ' || extract(epoch FROM clock_timestamp());\n";
	print $h "$stmt\n";
	print $h "SELECT 'T1 ' || extract(epoch FROM clock_timestamp());\n";
	close $h;
	my ($out, $err) = ('', '');
	my $ipc = IPC::Run::start(
		[ 'psql', '-X', '-At', '-h', $n1->host, '-p', $n1->port, '-d', 'postgres', '-f', $script ],
		'>', \$out, '2>', \$err);
	return { h => $ipc, out => \$out, err => \$err };
}

sub wait_warm
{
	my ($s) = @_;
	my $deadline = time + 60;
	while (${ $s->{out} } !~ /WARM (\d+)/ && time < $deadline) { $s->{h}->pump_nb; sleep 0.1; }
	${ $s->{out} } =~ /WARM (\d+)/ or die "the session did not start";
	return $1;
}

# waits for the session to end; the time its statement took (the ReadyForQuery that follows it counts)
sub finish
{
	my ($s) = @_;
	$s->{h}->finish;
	my ($t0, $t1);
	${ $s->{out} } =~ /T0 ([0-9.]+)/ and $t0 = $1;
	${ $s->{out} } =~ /T1 ([0-9.]+)/ and $t1 = $1;
	return ((defined $t0 && defined $t1) ? $t1 - $t0 : undef, ${ $s->{out} }, ${ $s->{err} });
}

sub fmt { return defined $_[0] ? sprintf('%.1f', $_[0]) : 'never'; }

# --- A: statement_timeout, on a session that holds a session to the node ---
{
	my $s = start_session(1, "SET statement_timeout = '2s';", "UPDATE public.ui SET v = v + 1 WHERE id = $remote;");
	wait_warm($s);
	cut();
	my ($elapsed, $out, $err) = finish($s);
	ok(defined $elapsed, 'A: the session finished its statement') or diag("$out\n$err");
	like($err, qr/canceling statement due to statement timeout/, 'A: the statement ended with the timeout');
	cmp_ok($elapsed // 999, '<', $LIMIT, 'A: statement_timeout = 2s ends the statement in ' . fmt($elapsed) . " s, not after node_timeout ($NODE_TIMEOUT s)");
	heal();
}

# --- B: pg_cancel_backend, C: pg_terminate_backend ---
for my $case (['B', 'pg_cancel_backend'], ['C', 'pg_terminate_backend'])
{
	my ($label, $fn) = @$case;
	my $s = start_session(1, '', "UPDATE public.ui SET v = v + 1 WHERE id = $remote;");
	my $pid = wait_warm($s);
	cut();
	$n1->poll_query_until('postgres',
		"SELECT count(*) = 1 FROM pg_stat_activity WHERE pid = $pid AND state = 'active' AND query LIKE 'UPDATE public.ui%'")
	  or diag('the statement did not start');
	sleep 1;
	my $t0 = time;
	is($n1->safe_psql('postgres', "SELECT $fn($pid)"), 't', "$label: $fn returns true");
	my $gone = $n1->poll_query_until('postgres',
		$fn eq 'pg_terminate_backend'
		? "SELECT count(*) = 0 FROM pg_stat_activity WHERE pid = $pid"
		: "SELECT count(*) = 0 FROM pg_stat_activity WHERE pid = $pid AND state = 'active' AND query LIKE 'UPDATE public.ui%'");
	my $took = time - $t0;
	ok($gone, "$label: the statement is gone") or diag('still active');
	cmp_ok($took, '<', $LIMIT, "$label: $fn acted in " . fmt($took) . " s, not after node_timeout ($NODE_TIMEOUT s)");
	eval { finish($s) };
	heal();
	$n1->poll_query_until('postgres', "SELECT count(*) = 0 FROM pg_stat_activity WHERE pid = $pid");
}

# --- D and E: a session that has not used the node opens one ---
{
	my $s = start_session(0, "SET statement_timeout = '2s';", "UPDATE public.ui SET v = v + 1 WHERE id = $remote;");
	my $pid = wait_warm($s);
	cut();
	my $seen = '';
	my $deadline = time + 4;
	while (time < $deadline && $seen eq '')
	{
		$seen = $n1->safe_psql('postgres',
			"SELECT coalesce(wait_event_type || '/' || wait_event, '') FROM pg_stat_activity WHERE pid = $pid AND state = 'active' AND query LIKE 'UPDATE public.ui%'");
		sleep 0.2 if $seen eq '';
	}
	my ($elapsed, $out, $err) = finish($s);
	ok(defined $elapsed, 'D: the session finished its statement') or diag("$out\n$err");
	like($err, qr/canceling statement due to statement timeout/, 'D: the statement ended with the timeout');
	cmp_ok($elapsed // 999, '<', $LIMIT, 'D: statement_timeout = 2s ends the wait for a new session in ' . fmt($elapsed) . " s, not after node_connect_timeout ($CONNECT s)");
	is($seen, 'Extension/KingresShardNodeConnect', 'E: the wait of the connect has a wait event of its own');
	heal();
}

# --- the node is back: the cluster works ---
heal();
like($n1->safe_psql('postgres', "UPDATE public.ui SET v = v + 100 WHERE id = $remote RETURNING v"), qr/^\d+$/,
	'the node is reachable again and a statement that routes to it works');

done_testing();
