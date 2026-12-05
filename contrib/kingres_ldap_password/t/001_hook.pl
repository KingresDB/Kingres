# contrib/kingres_ldap_password/t/001_hook.pl
#
# The hook of the stored LDAP bind password, on the bytes that kingresd's secret store writes (t/fixture, made by
# TestWriteHookFixture of kingres/control-plane/internal/secretstore). The module is built with -DKLP_TEST_FUNCS (make KLP_CPPFLAGS=-DKLP_TEST_FUNCS), which adds
# klp_test_hook(): the hook function that the server calls at login, with a failure raised as an ERROR of the call instead of ending the process.
#
# What is checked: the hook returns the stored password for a reference, and passes any other text on; every failure (a missing secret, a wrong key, another
# destination, a changed or renamed file, a file that is not private, a malformed reference, no setting) is refused with a fixed reason; and the password is in no
# log line, no process title, no error text and no setting, and is wiped when the authentication ends.
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use FindBin;
use File::Copy;
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

plan skip_all => 'the module is not built for Windows' if $PostgreSQL::Test::Utils::windows_os;

my $fx = "$FindBin::Bin/fixture";
my $marker = do { open(my $f, '<', "$fx/marker.txt") or die; my $l = <$f>; chomp $l; $l };
my ($prefix, $digits) = ($marker =~ /^(kingres-ldap-ref:1:dirsvc:)([0-9a-f]{32})$/) or die "marker $marker";
my $password = "Zx9-\"quote\\back#hash+space \xc3\xa9";    # bytes: the test password of the fixture

my $tmp = PostgreSQL::Test::Utils::tempdir;
my $store = "$tmp/secrets";

sub fresh_store
{
	system('rm', '-rf', $store);
	mkdir $store, 0700 or die;
	chmod 0700, $store;
	for my $n ('store.key', 'dirsvc.active.sealed', 'other.active.sealed')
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
CREATE FUNCTION klp_test_hook(text) RETURNS text AS 'kingres_ldap_password' LANGUAGE C;
CREATE FUNCTION klp_test_after_auth() RETURNS bool AS 'kingres_ldap_password' LANGUAGE C;
CREATE FUNCTION klp_test_buffer_clear() RETURNS bool AS 'kingres_ldap_password' LANGUAGE C;
});

sub hook
{
	my ($arg) = @_;
	(my $q = $arg) =~ s/'/''/g;
	my ($ret, $out, $err) = $node->psql('postgres', "SELECT klp_test_hook('$q')");
	return ($ret, $out, $err);
}

sub refused
{
	my ($name, $arg, $reason) = @_;
	my ($ret, $out, $err) = hook($arg);
	isnt($ret, 0, "$name: refused");
	like($err, qr/LDAP authentication failed for user/, "$name: the client sees a plain failure");
	is($out, '', "$name: nothing is returned");
	unlike($err, qr/\Q$password\E/, "$name: the error text has no password");
	my $log = slurp_file($node->logfile);
	like($log, qr/could not be used: \Q$reason\E\./, "$name: the log gives the fixed reason");
}

# 1. the reference gives the stored password, any other text goes on unchanged (a text that begins with the prefix of the reference but is not one is refused)
my ($ret, $out, $err) = hook($marker);
is($ret, 0, 'a reference resolves');
is($out, $password, 'the hook returns the stored password, whatever characters it has');
is($node->safe_psql('postgres', q{SELECT klp_test_hook('plain-literal')}), 'plain-literal', 'a value that is not a reference is passed on unchanged');
refused('another version of the reference', 'kingres-ldap-ref:2:dirsvc:' . $digits, 'the reference in pg_hba.conf is malformed');

# 2. the password is held in one buffer and wiped when the authentication ends
is($node->safe_psql('postgres', q{SELECT klp_test_buffer_clear()}), 't', 'a new session has a clear buffer');
is($node->safe_psql('postgres', "SELECT klp_test_hook('$marker') = klp_test_hook('$marker'), klp_test_buffer_clear(), klp_test_after_auth(), klp_test_buffer_clear()"), 't|f|t|t',
	'the password is in the buffer after the hook, and the end of the authentication wipes it');

# 3. a failure is a refusal with a fixed reason, and never a bind with an empty password
refused('a missing secret', 'kingres-ldap-ref:1:nosuch:' . $digits, 'a file of the store is missing');
refused('another destination', $prefix . '0' x 32, 'the stored secret is for another destination than the rule');
refused('a malformed digest', $prefix . 'xyz', 'the reference in pg_hba.conf is malformed');
refused('a name with a separator', 'kingres-ldap-ref:1:../dirsvc:' . $digits, 'the reference in pg_hba.conf is malformed');
refused('an empty name', 'kingres-ldap-ref:1::' . $digits, 'the reference in pg_hba.conf is malformed');
refused('a name that is too long', 'kingres-ldap-ref:1:' . ('a' x 65) . ':' . $digits, 'the reference in pg_hba.conf is malformed');
refused('no digest', 'kingres-ldap-ref:1:dirsvc', 'the reference in pg_hba.conf is malformed');

# a secret that is renamed does not open: the name is authenticated
copy("$store/dirsvc.active.sealed", "$store/renamed.active.sealed"); chmod 0600, "$store/renamed.active.sealed";
refused('a renamed file', 'kingres-ldap-ref:1:renamed:' . $digits, 'the stored secret does not open with the key of this server');
unlink "$store/renamed.active.sealed";

# a changed file does not open
{
	open(my $f, '<:raw', "$store/dirsvc.active.sealed") or die; local $/; my $b = <$f>; close $f;
	(my $c = $b) =~ s/("ct":")(.)/$1 . ($2 eq 'A' ? 'B' : 'A')/e;
	isnt($c, $b, 'the test changes the file');
	open(my $o, '>:raw', "$store/dirsvc.active.sealed") or die; print $o $c; close $o; chmod 0600, "$store/dirsvc.active.sealed";
	refused('a changed ciphertext', $marker, 'the stored secret does not open with the key of this server');
	(my $g = $b) =~ s/"gen":7/"gen":8/;
	isnt($g, $b, 'the test changes the generation');
	open($o, '>:raw', "$store/dirsvc.active.sealed") or die; print $o $g; close $o; chmod 0600, "$store/dirsvc.active.sealed";
	refused('a changed generation', $marker, 'the stored secret does not open with the key of this server');
	open($o, '>:raw', "$store/dirsvc.active.sealed") or die; print $o '{"v":1'; close $o; chmod 0600, "$store/dirsvc.active.sealed";
	refused('a file that is not JSON of the format', $marker, 'the stored secret file is not in the expected format');
	open($o, '>:raw', "$store/dirsvc.active.sealed") or die; print $o $b; close $o; chmod 0600, "$store/dirsvc.active.sealed";
}
is((hook($marker))[1], $password, 'the file put back opens again (a change of the file is read at the next login)');

# a wrong key
copy("$fx/wrong.key", "$store/store.key"); chmod 0600, "$store/store.key";
refused('a wrong key', $marker, 'the stored secret does not open with the key of this server');
copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";

# a key of the wrong size (a short key is read again for a moment, then refused)
{
	open(my $o, '>:raw', "$store/store.key") or die; print $o 'short'; close $o; chmod 0600, "$store/store.key";
	refused('a short key', $marker, 'the key of the store has the wrong size');
	copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";
}

# files that are not private to the server user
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
	copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";
}
unlink "$store/store.key";
refused('no key', $marker, 'a file of the store is missing');
copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";
is((hook($marker))[1], $password, 'everything put back: the reference resolves again');

# 4. the password is nowhere
my $log = slurp_file($node->logfile);
unlike($log, qr/\Q$password\E/, 'the server log does not hold the password');
unlike($log, qr/Zx9-/, 'the server log does not hold the start of the password');
like($log, qr/\Q$marker\E/, 'the statements in the log hold the reference, which is not a secret');
my $ps = `ps -eo args`;
unlike($ps, qr/Zx9-/, 'no process title holds the password');
is($node->safe_psql('postgres', q{SELECT setting FROM pg_settings WHERE name = 'kingres_ldap_password.store_dir'}), $store, 'the setting names the directory');
unlike($node->safe_psql('postgres', q{SELECT string_agg(name || '=' || coalesce(setting, ''), ' ') FROM pg_settings}), qr/Zx9-/, 'no setting holds the password');
unlike($node->safe_psql('postgres', q{SELECT coalesce(string_agg(query, ' '), '') FROM pg_stat_activity}), qr/Zx9-/, 'pg_stat_activity does not hold the password');

$node->stop;

# 5. no setting: the hook cannot find the store
my $node2 = PostgreSQL::Test::Cluster->new('nodir');
$node2->init;
$node2->append_conf('postgresql.conf', "shared_preload_libraries = 'kingres_ldap_password'\n");
$node2->start;
$node2->safe_psql('postgres', q{CREATE FUNCTION klp_test_hook(text) RETURNS text AS 'kingres_ldap_password' LANGUAGE C});
($ret, $out, $err) = $node2->psql('postgres', "SELECT klp_test_hook('$marker')");
isnt($ret, 0, 'no store_dir: refused');
like(slurp_file($node2->logfile), qr/kingres_ldap_password\.store_dir is not set to an absolute path/, 'no store_dir: the log says why');
$node2->stop;

# 6. a server that does not preload the module cannot load it
my $node3 = PostgreSQL::Test::Cluster->new('nopreload');
$node3->init;
$node3->start;
($ret, $out, $err) = $node3->psql('postgres', q{LOAD 'kingres_ldap_password'});
isnt($ret, 0, 'LOAD without the preload is refused');
like($err, qr/must be loaded through shared_preload_libraries/, 'and says why');
$node3->stop;

done_testing();
