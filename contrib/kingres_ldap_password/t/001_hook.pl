# contrib/kingres_ldap_password/t/001_hook.pl
#
# The hook of the stored LDAP bind password, on the bytes that kingresd's secret store writes (t/fixture, made by
# TestWriteHookFixture of kingres/control-plane/internal/secretstore). The module is built with -DKLP_TEST_FUNCS (make KLP_CPPFLAGS=-DKLP_TEST_FUNCS), which adds
# klp_test_hook(): the hook function that the server calls at login, with the matched rule given in its arguments and a failure raised as an ERROR of the call
# instead of ending the process. These tests cannot show that the server calls the hook (a build without LDAP never does); t/002_ldap_login.pl does.
#
# What is checked: the hook returns the stored password for a reference, and passes any other text on; the reference is bound to the matched rule (a reference
# copied onto a rule that points elsewhere is refused); every failure (a missing secret, a wrong key, another destination, a changed or renamed file, a file that
# is not private or not regular, a malformed reference, no setting) is refused with a fixed reason and the code of a failed login; the password is in no log
# line (only the log text of the case itself is read), no process title and no setting; and it is wiped when the authentication ends and when the backend exits.
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use FindBin;
use File::Copy;
use Digest::SHA qw(sha256_hex);
use POSIX qw(mkfifo);
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

plan skip_all => 'the module is not built for Windows' if $PostgreSQL::Test::Utils::windows_os;

my $fx = "$FindBin::Bin/fixture";
my $marker = do { open(my $f, '<', "$fx/marker.txt") or die; my $l = <$f>; chomp $l; $l };
my ($prefix, $digits) = ($marker =~ /^(kingres-ldap-ref:1:dirsvc:)([0-9a-f]{32})$/) or die "marker $marker";
my $marker_root = do { open(my $f, '<', "$fx/marker-ldaproot.txt") or die; my $l = <$f>; chomp $l; $l };
my $password = "Zx9-\"quote\\back#hash+space \xc3\xa9";    # bytes: the test password of the fixture

# the rule that the fixture secret "dirsvc" was made for (as pg_hba.conf spells it), and the one of "ldaproot"
my %rule = (servers => 'ldap1.example.org ldap2.example.org', port => 636, scheme => 'ldaps', tls => 0,
	basedn => 'ou=people,dc=example,dc=org', binddn => 'cn=svc,dc=example,dc=org');
my %rule_root = (servers => 'localhost', port => 389, scheme => 'ldap', tls => 1,
	basedn => 'dc=example,dc=net', binddn => 'cn=Manager,dc=example,dc=net');

my $tmp = PostgreSQL::Test::Utils::tempdir;
my $store = "$tmp/secrets";

sub fresh_store
{
	system('rm', '-rf', $store);
	mkdir $store, 0700 or die;
	chmod 0700, $store;
	for my $n ('store.key', 'dirsvc.active.sealed', 'ldaproot.active.sealed', 'other.active.sealed')
	{
		copy("$fx/$n", "$store/$n") or die "copy $n: $!";
		chmod 0600, "$store/$n";
	}
}
fresh_store();

my $node = PostgreSQL::Test::Cluster->new('hook');
$node->init;
$node->append_conf('postgresql.conf', qq{
shared_preload_libraries = 'kingres_ldap_password'
kingres_ldap_password.store_dir = '$store'
log_statement = 'all'
});
$node->start;
$node->safe_psql('postgres', q{
CREATE FUNCTION klp_test_hook(text, text, int, text, bool, text, text) RETURNS text AS 'kingres_ldap_password' LANGUAGE C;
CREATE FUNCTION klp_test_after_auth() RETURNS bool AS 'kingres_ldap_password' LANGUAGE C;
CREATE FUNCTION klp_test_buffer_clear() RETURNS bool AS 'kingres_ldap_password' LANGUAGE C;
CREATE FUNCTION klp_test_auth_hook_installed() RETURNS bool AS 'kingres_ldap_password' LANGUAGE C;
CREATE FUNCTION klp_test_exit_file(text) RETURNS bool AS 'kingres_ldap_password' LANGUAGE C;
CREATE FUNCTION klp_test_uid_shift_set(int) RETURNS bool AS 'kingres_ldap_password' LANGUAGE C;
});

sub sq { my ($s) = @_; return 'NULL' unless defined $s; $s =~ s/'/''/g; return "'$s'"; }

# the SQL of one call of the hook with a reference and a rule (the rule of the fixture unless a member is given; rule => 'none' is a connection without a rule)
sub hook_sql
{
	my ($arg, %o) = @_;
	my %r = (%rule, %o);
	return 'SELECT klp_test_hook(' . sq($arg) . ', NULL, NULL, NULL, NULL, NULL, NULL)' if ($o{none});
	return 'SELECT klp_test_hook(' . join(', ', sq($arg), sq($r{servers}), (defined $r{port} ? $r{port} : 'NULL'), sq($r{scheme}),
		($r{tls} ? 'true' : 'false'), sq($r{basedn}), sq($r{binddn})) . ')';
}

sub hook
{
	my ($arg, %o) = @_;
	my ($ret, $out, $err) = $node->psql('postgres', hook_sql($arg, %o));
	return ($ret, $out, $err);
}

sub refused
{
	my ($name, $arg, $reason, %o) = @_;
	my $off = -s $node->logfile;    # only what this case wrote to the log is read
	my ($ret, $out, $err) = hook($arg, %o);
	isnt($ret, 0, "$name: refused");
	like($err, qr/LDAP authentication failed for user/, "$name: the client sees a plain failure");
	is($out, '', "$name: nothing is returned");
	unlike($err, qr/\Q$password\E/, "$name: the error text has no password");
	my $log = slurp_file($node->logfile, $off);
	like($log, qr/could not be used: \Q$reason\E\./, "$name: the log gives the fixed reason");
	unlike($log, qr/Zx9-/, "$name: this case wrote no password to the log");
}

# 1. the reference gives the stored password, any other text goes on unchanged
my ($ret, $out, $err) = hook($marker);
is($ret, 0, 'a reference resolves');
is($out, $password, 'the hook returns the stored password, whatever characters it has');
is((hook($marker, servers => 'LDAP1.Example.ORG ldap2.example.org'))[1], $password, 'the names of the servers are compared in lower case');
is((hook($marker_root, %rule_root))[1], 'Sl4pd-r00t-pw', 'a second secret, with another rule');
is((hook($marker, port => 0, scheme => 'ldaps'))[1], $password, 'no port in the rule is the default port of the scheme');
is($node->safe_psql('postgres', q{SELECT klp_test_hook('plain-literal', NULL, NULL, NULL, NULL, NULL, NULL)}), 'plain-literal', 'a value that is not a reference is passed on unchanged');
refused('another version of the reference', 'kingres-ldap-ref:2:dirsvc:' . $digits, 'the reference in pg_hba.conf is malformed');

# 2. the reference is bound to the rule: a reference copied onto a rule that points elsewhere is refused
my $elsewhere = 'the stored secret is for another destination than the rule';
refused('another server', $marker, $elsewhere, servers => 'ldap.evil.example.org');
refused('one server of two', $marker, $elsewhere, servers => 'ldap1.example.org');
refused('another port', $marker, $elsewhere, port => 637);
refused('another scheme', $marker, $elsewhere, scheme => 'ldap');
refused('starttls where there was none', $marker, $elsewhere, tls => 1);
refused('another base DN', $marker, $elsewhere, basedn => 'dc=evil');
refused('another bind DN', $marker, $elsewhere, binddn => 'cn=admin,dc=example,dc=org');
refused('a connection without a rule', $marker, 'the rule that matched the connection is not known', none => 1);
refused('a reference of the second secret on the first rule', $marker_root, $elsewhere);

# 3. the password is held in one buffer, wiped when the authentication ends, with the hook of the server in place
is($node->safe_psql('postgres', q{SELECT klp_test_auth_hook_installed()}), 't', 'ClientAuthentication_hook is the hook of the module');
is($node->safe_psql('postgres', q{SELECT klp_test_buffer_clear()}), 't', 'a new session has a clear buffer');
is($node->safe_psql('postgres', "SELECT (SELECT length(p) FROM (" . hook_sql($marker) . " AS p) x) > 0, klp_test_buffer_clear(), klp_test_after_auth(), klp_test_buffer_clear()"),
	't|f|t|t', 'the password is in the buffer after the hook, and the end of the authentication wipes it');

# 4. the wipe at the exit of the backend is registered by the hook in that backend (the postmaster's own callbacks do not survive the fork)
{
	my $exitfile = "$tmp/exit-wipe.txt";
	unlink $exitfile;
	$node->safe_psql('postgres', 'SELECT klp_test_exit_file(' . sq($exitfile) . '), (' . hook_sql($marker) . ') IS NOT NULL');
	my $got = '';
	for (1 .. 50)
	{
		$got = -f $exitfile ? slurp_file($exitfile) : '';
		last if $got =~ /clean/;
		select(undef, undef, undef, 0.1);
	}
	is($got, "dirty\nclean\n", 'the backend runs the wipe at exit twice (before shmem exit, proc exit): the first finds the password, the second a clear buffer');
	my $exitfile2 = "$tmp/exit-none.txt";
	unlink $exitfile2;
	$node->safe_psql('postgres', 'SELECT klp_test_exit_file(' . sq($exitfile2) . ')');
	select(undef, undef, undef, 0.5);
	ok(!-f $exitfile2, 'a backend that never used a reference registers nothing');
}

# 5. a failure is a refusal with a fixed reason, and never a bind with an empty password; the code is that of a failed login
refused('a missing secret', 'kingres-ldap-ref:1:nosuch:' . $digits, 'a file of the store is missing');
refused('another destination (the digits)', $prefix . '0' x 32, $elsewhere);
refused('a malformed digest', $prefix . 'xyz', 'the reference in pg_hba.conf is malformed');
refused('a name with a separator', 'kingres-ldap-ref:1:../dirsvc:' . $digits, 'the reference in pg_hba.conf is malformed');
refused('an empty name', 'kingres-ldap-ref:1::' . $digits, 'the reference in pg_hba.conf is malformed');
refused('a name that is too long', 'kingres-ldap-ref:1:' . ('a' x 65) . ':' . $digits, 'the reference in pg_hba.conf is malformed');
refused('no digest', 'kingres-ldap-ref:1:dirsvc', 'the reference in pg_hba.conf is malformed');
(my $state_sql = hook_sql($marker, port => 637)) =~ s/^SELECT /PERFORM /;
($ret, $out, $err) = $node->psql('postgres', "DO \$\$ BEGIN $state_sql; EXCEPTION WHEN OTHERS THEN RAISE NOTICE 'sqlstate=%', SQLSTATE; END \$\$");
like($err, qr/sqlstate=28P01/, 'the code of a failure is invalid_password (28P01), the code of a failed login, so it tells nothing more');

# a secret that is renamed does not open: the name is authenticated
copy("$store/dirsvc.active.sealed", "$store/renamed.active.sealed"); chmod 0600, "$store/renamed.active.sealed";
refused('a renamed file', 'kingres-ldap-ref:1:renamed:' . $digits, 'the stored secret is for another destination than the rule');    # the rule names "renamed" in its tuple: the tuple of the file does not
unlink "$store/renamed.active.sealed";

# a changed file does not open
{
	open(my $f, '<:raw', "$store/dirsvc.active.sealed") or die; local $/; my $b = <$f>; close $f;
	my $write = sub { open(my $o, '>:raw', "$store/dirsvc.active.sealed") or die; print $o $_[0]; close $o; chmod 0600, "$store/dirsvc.active.sealed"; };
	(my $c = $b) =~ s/("ct":")(.)/$1 . ($2 eq 'A' ? 'B' : 'A')/e;
	isnt($c, $b, 'the test changes the file');
	$write->($c);
	refused('a changed ciphertext', $marker, 'the stored secret does not open with the key of this server');
	(my $g = $b) =~ s/"gen":7/"gen":8/;
	isnt($g, $b, 'the test changes the generation');
	$write->($g);
	refused('a changed generation', $marker, 'the stored secret does not open with the key of this server');
	$write->('{"v":1');
	refused('a file that is not JSON of the format', $marker, 'the stored secret file is not in the expected format');
	(my $n = $b) =~ s/\}\s*$/,"x":{"y":1}}/;
	isnt($n, $b, 'the test nests an object');
	$write->($n);
	refused('a nested object', $marker, 'the stored secret file is not in the expected format');
	(my $a = $b) =~ s/\}\s*$/,"x":[1]}/;
	$write->($a);
	refused('an array', $marker, 'the stored secret file is not in the expected format');
	(my $v = $b) =~ s/"v":1/"v":10/;
	$write->($v);
	refused('another format version', $marker, 'the stored secret file is not in the expected format');

	# the tuple is authenticated data: a file whose tuple was changed, with the digits of the new tuple in the reference and a rule that describes the new tuple,
	# passes the digest and the rule and is stopped by the AEAD
	my ($tuple) = $b =~ /"tuple":"([^"]*)"/ or die 'no tuple in the file';
	(my $tt = $tuple) =~ s/cn=svc/cn=sv2/;
	isnt($tt, $tuple, 'the test changes the tuple');
	(my $t = $b) =~ s/\Q$tuple\E/$tt/;
	$write->($t);
	my $newdigits = substr(sha256_hex($tt), 0, 32);
	refused('a changed tuple with its own digits and rule', $prefix . $newdigits, 'the stored secret does not open with the key of this server', binddn => 'cn=sv2,dc=example,dc=org');
	refused('a changed tuple, the old digits', $marker, 'the stored secret is for another destination than the rule', binddn => 'cn=sv2,dc=example,dc=org');
	$write->($b);
}
is((hook($marker))[1], $password, 'the file put back opens again (a change of the file is read at the next login)');

# a wrong key
copy("$fx/wrong.key", "$store/store.key"); chmod 0600, "$store/store.key";
refused('a wrong key', $marker, 'the stored secret does not open with the key of this server');
copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";

# a key of the wrong size (a short key is read, then refused)
{
	open(my $o, '>:raw', "$store/store.key") or die; print $o 'short'; close $o; chmod 0600, "$store/store.key";
	refused('a short key', $marker, 'the key of the store has the wrong size');
	copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";
}

# files that are not private to the server user, or not regular
chmod 0640, "$store/store.key";
refused('a key that the group can read', $marker, 'a file of the store is not private to the server user');
chmod 0600, "$store/store.key";
chmod 0644, "$store/dirsvc.active.sealed";
refused('a sealed file that others can read', $marker, 'a file of the store is not private to the server user');
chmod 0600, "$store/dirsvc.active.sealed";
chmod 0755, $store;
refused('a directory that others can enter', $marker, 'the store directory is not private to the server user');
chmod 0700, $store;
{
	unlink "$store/store.key";
	symlink("$fx/store.key", "$store/store.key") or die;
	refused('a key that is a symbolic link', $marker, 'a file of the store cannot be opened');
	unlink "$store/store.key";
	mkdir "$store/store.key", 0700 or die;
	refused('a key that is a directory', $marker, 'a file of the store is not a regular file');
	rmdir "$store/store.key";
	mkfifo("$store/store.key", 0600) or die;
	refused('a key that is a FIFO (it must not block)', $marker, 'a file of the store is not a regular file');
	unlink "$store/store.key";
	copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";
}
unlink "$store/store.key";
refused('no key', $marker, 'a file of the store is missing');
copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";

# the user id that the files must belong to (shifted by the test build: the test does not run as root)
{
	my $off = -s $node->logfile;
	($ret, $out, $err) = $node->psql('postgres', 'SELECT klp_test_uid_shift_set(1), (' . hook_sql($marker) . ') IS NOT NULL');
	isnt($ret, 0, 'files of another user: refused');
	like(slurp_file($node->logfile, $off), qr/could not be used: the store directory is not private to the server user\./, 'files of another user: the log says why');
}
is((hook($marker))[1], $password, 'everything put back: the reference resolves again');

# 6. the password is nowhere
my $log = slurp_file($node->logfile);
unlike($log, qr/\Q$password\E/, 'the server log does not hold the password');
unlike($log, qr/Zx9-/, 'the server log does not hold the start of the password');
unlike($log, qr/Sl4pd-r00t/, 'the server log does not hold the password of the second secret');
like($log, qr/\Q$marker\E/, 'the statements in the log hold the reference, which is not a secret');
my $ps = `ps -eo args`;
unlike($ps, qr/Zx9-/, 'no process title holds the password');
is($node->safe_psql('postgres', q{SELECT setting FROM pg_settings WHERE name = 'kingres_ldap_password.store_dir'}), $store, 'the setting names the directory');
unlike($node->safe_psql('postgres', q{SELECT string_agg(name || '=' || coalesce(setting, ''), ' ') FROM pg_settings}), qr/Zx9-/, 'no setting holds the password');
unlike($node->safe_psql('postgres', q{SELECT coalesce(string_agg(query, ' '), '') FROM pg_stat_activity}), qr/Zx9-/, 'pg_stat_activity does not hold the password');

$node->stop;

# 7. a store directory that is a symbolic link is refused (the directory is opened with O_NOFOLLOW)
my $node4 = PostgreSQL::Test::Cluster->new('dirlink');
$node4->init;
my $link = "$tmp/secrets-link";
symlink($store, $link) or die;
$node4->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_ldap_password'\nkingres_ldap_password.store_dir = '$link'\n");
$node4->start;
$node4->safe_psql('postgres', q{CREATE FUNCTION klp_test_hook(text, text, int, text, bool, text, text) RETURNS text AS 'kingres_ldap_password' LANGUAGE C});
{
	my $off = -s $node4->logfile;
	($ret, $out, $err) = $node4->psql('postgres', hook_sql($marker));
	isnt($ret, 0, 'a store directory that is a symbolic link: refused');
	like(slurp_file($node4->logfile, $off), qr/could not be used: the store directory is missing\./, 'and the log says why');
}
$node4->stop;

# 8. no setting: the hook cannot find the store
my $node2 = PostgreSQL::Test::Cluster->new('nodir');
$node2->init;
$node2->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_ldap_password'\n");
$node2->start;
$node2->safe_psql('postgres', q{CREATE FUNCTION klp_test_hook(text, text, int, text, bool, text, text) RETURNS text AS 'kingres_ldap_password' LANGUAGE C});
($ret, $out, $err) = $node2->psql('postgres', hook_sql($marker));
isnt($ret, 0, 'no store_dir: refused');
like(slurp_file($node2->logfile), qr/kingres_ldap_password\.store_dir is not set to an absolute path/, 'no store_dir: the log says why');
$node2->stop;

# 9. a server that does not preload the module cannot load it
my $node3 = PostgreSQL::Test::Cluster->new('nopreload');
$node3->init;
$node3->start;
($ret, $out, $err) = $node3->psql('postgres', q{LOAD 'kingres_ldap_password'});
isnt($ret, 0, 'LOAD without the preload is refused');
like($err, qr/must be loaded through shared_preload_libraries/, 'and says why');
$node3->stop;

done_testing();
