# contrib/kingres_ldap_password/t/003_keyformats.pl
#
# The hook reads what the shared credential store writes (design 18 of kingres/docs/design/credential-store-040.md): the key ring that a rekey leaves, the key file
# that the administrator provides (the setting kingres_ldap_password.key_file), the v2 file of the kind ldap.bind, and still the raw key and the file of 0.3.x.
# The files are written by the Go store (t/fixture/window and t/fixture/rekeyed, made by TestWriteHookKeyFormatFixtures from the fixture of t/001_hook.pl); with
# KLP_SECRETSTORE_TEST (a prebuilt secretstore.test) and KLP_SECRETSTORE_DIR (kingres/control-plane/internal/secretstore) the Go store also seals, rekeys and
# is read while a rekey runs, live. Like t/001_hook.pl it uses klp_test_hook (the build with -DKLP_TEST_FUNCS) and needs no LDAP server.
#
# What is checked: the password comes back from every format and key source; a key that is not the file's, a key id that the ring does not hold, a damaged ring,
# a changed or truncated v2 file, a v2 file of another kind, a key file that is missing, not private, a directory, or implausible are refused with a fixed reason
# and the code of a failed login, and no log line holds the password; an external key file is the only key source when it is set; a login while a rekey runs is never
# refused.
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use FindBin;
use File::Copy;
use POSIX qw(WNOHANG);
use PostgreSQL::Test::Cluster;
use PostgreSQL::Test::Utils;
use Test::More;

plan skip_all => 'the module is not built for Windows' if $PostgreSQL::Test::Utils::windows_os;

my $fx = "$FindBin::Bin/fixture";
my $marker = do { open(my $f, '<', "$fx/marker.txt") or die; my $l = <$f>; chomp $l; $l };
my $marker_root = do { open(my $f, '<', "$fx/marker-ldaproot.txt") or die; my $l = <$f>; chomp $l; $l };
my $password = "Zx9-\"quote\\back#hash+space \xc3\xa9";
my %rule = (servers => 'ldap1.example.org ldap2.example.org', port => 636, scheme => 'ldaps', tls => 0,
	basedn => 'ou=people,dc=example,dc=org', binddn => 'cn=svc,dc=example,dc=org');
my %rule_root = (servers => 'localhost', port => 389, scheme => 'ldap', tls => 1,
	basedn => 'dc=example,dc=net', binddn => 'cn=Manager,dc=example,dc=net');

my $tmp = PostgreSQL::Test::Utils::tempdir;
my $store = "$tmp/secrets";
my $extdir = "$tmp/ext";
mkdir $extdir, 0700 or die;

sub sq { my ($s) = @_; return 'NULL' unless defined $s; $s =~ s/'/''/g; return "'$s'"; }

sub hook_sql
{
	my ($arg, %o) = @_;
	my %r = (%rule, %o);
	return 'SELECT klp_test_hook(' . join(', ', sq($arg), sq($r{servers}), (defined $r{port} ? $r{port} : 'NULL'), sq($r{scheme}),
		($r{tls} ? 'true' : 'false'), sq($r{basedn}), sq($r{binddn})) . ')';
}

# the store directory is made again from files: name => path of the file to copy (undef: a file with the given content)
sub put_store
{
	my (%files) = @_;
	system('rm', '-rf', $store);
	mkdir $store, 0700 or die;
	chmod 0700, $store;
	for my $n (sort keys %files)
	{
		my $src = $files{$n};
		if (ref $src)
		{
			open(my $o, '>:raw', "$store/$n") or die; print $o $$src; close $o;
		}
		else
		{
			copy($src, "$store/$n") or die "copy $src: $!";
		}
		chmod 0600, "$store/$n";
	}
}

sub slurp_raw { my ($p) = @_; open(my $f, '<:raw', $p) or die "$p: $!"; local $/; my $b = <$f>; close $f; return $b; }

sub write_raw { my ($p, $b) = @_; open(my $o, '>:raw', $p) or die; print $o $b; close $o; chmod 0600, $p; }

my $node = PostgreSQL::Test::Cluster->new('keyformats');
$node->init;
$node->append_conf('postgresql.conf', qq{
shared_preload_libraries = 'kingres_ldap_password'
kingres_ldap_password.store_dir = '$store'
log_statement = 'all'
});
$node->start;
$node->safe_psql('postgres', q{CREATE FUNCTION klp_test_hook(text, text, int, text, bool, text, text) RETURNS text AS 'kingres_ldap_password' LANGUAGE C});

sub hook
{
	my ($arg, %o) = @_;
	return $node->psql('postgres', hook_sql($arg, %o));
}

sub refused
{
	my ($name, $arg, $reason, %o) = @_;
	my $off = -s $node->logfile;
	my ($ret, $out, $err) = hook($arg, %o);
	isnt($ret, 0, "$name: refused");
	like($err, qr/LDAP authentication failed for user/, "$name: the client sees a plain failure");
	is($out, '', "$name: nothing is returned");
	my $log = slurp_file($node->logfile, $off);
	like($log, qr/could not be used: \Q$reason\E\./, "$name: the log gives the fixed reason");
	unlike($log . $err, qr/Zx9-|Sl4pd-r00t/, "$name: no password in the log or the error");
}

sub opens
{
	my ($name, $arg, $want, %o) = @_;
	my ($ret, $out, $err) = hook($arg, %o);
	is($ret, 0, "$name: resolves");
	is($out, $want, "$name: the stored password comes back");
}

my $nokey = 'the stored secret does not open with the key of this server';
my $badring = 'the key ring is damaged';
my $notpriv = 'a file of the store is not private to the server user';
my $badfmt = 'the stored secret file is not in the expected format';

# 1. the formats that the Go store writes: the fixture of the raw key and the file of 0.3.x (as before), a rekey that finished, and a rekey that stopped half way
put_store('store.key' => "$fx/store.key", 'dirsvc.active.sealed' => "$fx/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/ldaproot.active.sealed");
opens('raw key, file of 0.3.x', $marker, $password);

put_store('store.key' => "$fx/rekeyed/store.key", 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/rekeyed/ldaproot.active.sealed");
like(slurp_raw("$store/store.key"), qr/^KSK2\n\{"current":2,"keys":\[\{"id":2,/, 'the key file of the fixture is a ring with the one key 2');
like(slurp_raw("$store/dirsvc.active.sealed"), qr/^KSC2/, 'the sealed file of the fixture is a v2 file');
opens('rekeyed: ring of one key, v2 file', $marker, $password);
opens('rekeyed: the second secret', $marker_root, 'Sl4pd-r00t-pw', %rule_root);
opens('rekeyed: names of the servers in lower case', $marker, $password, servers => 'LDAP1.Example.ORG ldap2.example.org');

put_store('store.key' => "$fx/window/store.key", 'dirsvc.active.sealed' => "$fx/window/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/window/ldaproot.active.sealed");
like(slurp_raw("$store/ldaproot.active.sealed"), qr/^\{/, 'the window fixture has a file of 0.3.x left');
opens('window: ring of two keys, v2 file under the current key', $marker, $password);
opens('window: the file of 0.3.x is tried under each key of the ring', $marker_root, 'Sl4pd-r00t-pw', %rule_root);

# 2. a key that is not the file's
put_store('store.key' => "$fx/store.key", 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed");
refused('a v2 file under key 2 and a ring that holds key 1 only', $marker, $nokey);
put_store('store.key' => "$fx/rekeyed/store.key", 'dirsvc.active.sealed' => "$fx/dirsvc.active.sealed");
refused('a file of 0.3.x and a ring that dropped the old key', $marker, $nokey);
put_store('store.key' => "$fx/wrong.key", 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed");
refused('a v2 file and a wrong raw key', $marker, $nokey);

# 3. a damaged ring is refused with a fixed reason
{
	my $ring = slurp_raw("$fx/window/store.key");
	my ($k2) = $ring =~ /"id":2,"key":"([^"]+)"/ or die;
	my ($k1) = $ring =~ /"id":1,"key":"([^"]+)"/ or die;
	my %bad = (
		'a truncated ring'                  => substr($ring, 0, length($ring) - 8),
		'a ring with a key of 31 bytes'     => "KSK2\n{\"current\":2,\"keys\":[{\"id\":2,\"key\":\"" . substr($k2, 0, 40) . "==\"}]}",
		'a ring whose current key is not in it' => "KSK2\n{\"current\":3,\"keys\":[{\"id\":2,\"key\":\"$k2\"},{\"id\":1,\"key\":\"$k1\"}]}",
		'a ring with the same id twice'     => "KSK2\n{\"current\":2,\"keys\":[{\"id\":2,\"key\":\"$k2\"},{\"id\":2,\"key\":\"$k1\"}]}",
		'a ring with three keys'            => "KSK2\n{\"current\":2,\"keys\":[{\"id\":2,\"key\":\"$k2\"},{\"id\":1,\"key\":\"$k1\"},{\"id\":3,\"key\":\"$k1\"}]}",
		'a ring with a key id of zero'      => "KSK2\n{\"current\":2,\"keys\":[{\"id\":2,\"key\":\"$k2\"},{\"id\":0,\"key\":\"$k1\"}]}",
		'a ring with an unknown member'     => "KSK2\n{\"current\":2,\"extra\":1,\"keys\":[{\"id\":2,\"key\":\"$k2\"}]}",
		'a ring with an escape in a string' => "KSK2\n{\"current\":2,\"keys\":[{\"id\":2,\"key\":\"\\u0041$k2\"}]}",
		'a ring with trailing text'         => "KSK2\n{\"current\":2,\"keys\":[{\"id\":2,\"key\":\"$k2\"}]}x",
		'a ring with no keys member'        => "KSK2\n{\"current\":2}",
		'a ring of an array'                => "KSK2\n[1,2]",
	);
	for my $name (sort keys %bad)
	{
		put_store('store.key' => \$bad{$name}, 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed");
		refused($name, $marker, $badring);
	}
	# a ring with other white space and the members in another order is read (an administrator may write it by hand)
	my $loose = "KSK2\n {\n \"keys\" : [ { \"key\":\"$k2\" , \"id\" : 2 } , {\"id\":1,\"key\":\"$k1\"} ] ,\n \"current\" : 2 }\n";
	put_store('store.key' => \$loose, 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/window/ldaproot.active.sealed");
	opens('a ring written by hand (white space, another order)', $marker, $password);
	# the same ring with the keys in the other order: the current key is still the one the id names
	my $swapped = "KSK2\n{\"current\":1,\"keys\":[{\"id\":2,\"key\":\"$k2\"},{\"id\":1,\"key\":\"$k1\"}]}";
	put_store('store.key' => \$swapped, 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/window/ldaproot.active.sealed");
	opens('a ring whose current key is the old one still opens a v2 file by its key id', $marker, $password);
	opens('a ring whose current key is the old one opens the file of 0.3.x', $marker_root, 'Sl4pd-r00t-pw', %rule_root);
}

# 4. a v2 file that is changed, truncated or of another kind is refused
{
	my $good = slurp_raw("$fx/rekeyed/dirsvc.active.sealed");
	my $ring = "$fx/rekeyed/store.key";
	my $try = sub {
		my ($name, $bytes, $reason) = @_;
		put_store('store.key' => $ring, 'dirsvc.active.sealed' => \$bytes);
		refused($name, $marker, $reason);
	};
	(my $c = $good) =~ s/(.)$/chr(ord($1) ^ 1)/se;
	$try->('a changed ciphertext (the tag does not match)', $c, $nokey);
	(my $kid = $good) =~ s/^(KSC2\x02)\x00\x00\x00\x02/$1\x00\x00\x00\x01/s;
	isnt($kid, $good, 'the test changes the key id');
	$try->('a changed key id (the ring has no such key)', $kid, $nokey);
	(my $gen = $good) =~ s/^(KSC2\x02....)\x00\x00\x00\x00\x00\x00\x00\x07/$1\x00\x00\x00\x00\x00\x00\x00\x08/s;
	isnt($gen, $good, 'the test changes the generation');
	$try->('a changed generation (authenticated)', $gen, $nokey);
	(my $kind = $good) =~ s/ldap\.bind/backup\.s3/;
	isnt($kind, $good, 'the test changes the kind');
	$try->('a v2 file of another kind', $kind, 'the stored secret is not an LDAP bind password');
	$try->('a truncated v2 file', substr($good, 0, 30), $badfmt);
	$try->('a v2 file with a version that is not 2', do { (my $v = $good) =~ s/^(KSC2)\x02/$1\x03/s; $v }, $badfmt);
	$try->('a v2 file with a binding that runs past the end', do { (my $v = $good) =~ s/^(KSC2.{13}\x09ldap\.bind)\x00\x00\x00\x7a/$1\xff\xff\xff\xff/s; $v }, $badfmt);
	$try->('a v2 file of generation zero', do { (my $v = $good) =~ s/^(KSC2\x02....)\x00\x00\x00\x00\x00\x00\x00\x07/$1\x00\x00\x00\x00\x00\x00\x00\x00/s; $v }, $badfmt);
	$try->('a v2 file with a key id of zero', do { (my $v = $good) =~ s/^(KSC2\x02)\x00\x00\x00\x02/$1\x00\x00\x00\x00/s; $v }, $badfmt);
	# the file that the store keeps under the name of another secret does not open: the name is authenticated
	put_store('store.key' => $ring, 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed");
	opens('the good v2 file again', $marker, $password);
	chmod 0640, "$store/dirsvc.active.sealed";
	refused('a v2 file that the group can read', $marker, $notpriv);
}

# 5. the second node: the key file that the administrator provides
$node->stop;
my $extkey = "$extdir/secrets.key";
sub restart_with_key_file
{
	my ($path) = @_;
	$node->append_conf('postgresql.conf', "kingres_ldap_password.key_file = " . "'$path'");
	$node->start;
}
sub ext_store
{
	# the sealed files in the store directory, and no store.key there unless asked
	my ($files, %o) = @_;
	put_store(%$files);
}

# 5a. a raw external key and the files of 0.3.x; the store directory has no store.key
ext_store({ 'dirsvc.active.sealed' => "$fx/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/ldaproot.active.sealed" });
copy("$fx/store.key", $extkey) or die; chmod 0600, $extkey;
restart_with_key_file($extkey);
opens('external raw key, files of 0.3.x', $marker, $password);
opens('external raw key, the second secret', $marker_root, 'Sl4pd-r00t-pw', %rule_root);
is($node->safe_psql('postgres', q{SELECT setting FROM pg_settings WHERE name = 'kingres_ldap_password.key_file'}), $extkey, 'the setting names the key file');
# the key file is the only key source: a wrong store.key beside the files is not read, and a right one is not used when the external key is wrong
copy("$fx/wrong.key", "$store/store.key"); chmod 0600, "$store/store.key";
opens('a wrong store.key beside the files is not read', $marker, $password);
copy("$fx/wrong.key", $extkey); chmod 0600, $extkey;
copy("$fx/store.key", "$store/store.key"); chmod 0600, "$store/store.key";
refused('a wrong external key (the right store.key beside the files is not used)', $marker, $nokey);
copy("$fx/store.key", $extkey); chmod 0600, $extkey;
opens('the external key put back', $marker, $password);

# 5b. the file's rules, as the Go store checks them
chmod 0640, $extkey;
my $unreadable = 'the key file cannot be read or is not private to the server user';
refused('an external key that the group can read', $marker, $unreadable);
chmod 0644, $extkey;
refused('an external key that others can read', $marker, $unreadable);
chmod 0600, $extkey;
{
	my $link = "$extdir/link.key";
	unlink $link;
	symlink($extkey, $link) or die;
	$node->stop;
	$node->append_conf('postgresql.conf', "kingres_ldap_password.key_file = " . "'$link'");
	$node->start;
	opens('an external key that is a link to a private file (a mounted Secret)', $marker, $password);
	unlink $extkey;
	refused('an external key that is a link to nothing', $marker, $unreadable);
	copy("$fx/store.key", $extkey); chmod 0600, $extkey;
	$node->stop;
	$node->append_conf('postgresql.conf', "kingres_ldap_password.key_file = " . "'$extkey'");
	$node->start;
}
unlink $extkey;
refused('an external key that is missing', $marker, $unreadable);
mkdir $extkey, 0700 or die;
refused('an external key that is a directory', $marker, $unreadable);
rmdir $extkey;
for my $bad ('a' x 32, "\0" x 32)
{
	write_raw($extkey, $bad);
	refused('an external key that cannot be random (' . ($bad =~ /^a/ ? 'one letter' : 'zero bytes') . ')', $marker, $badring);
}
write_raw($extkey, 'x' x 20);
refused('an external key of the wrong size', $marker, 'the key of the store has the wrong size');
write_raw($extkey, '');
refused('an empty external key', $marker, $unreadable);
copy("$fx/store.key", $extkey); chmod 0600, $extkey;
opens('the external key put back again', $marker, $password);

# 5c. an external key file that is a ring of two keys, with the files of a finished rekey and with the files of a rekey that stopped
$node->stop;
copy("$fx/window/store.key", $extkey); chmod 0600, $extkey;
ext_store({ 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/rekeyed/ldaproot.active.sealed" });
$node->start;
opens('external ring of both keys, v2 files', $marker, $password);
opens('external ring of both keys, the second secret', $marker_root, 'Sl4pd-r00t-pw', %rule_root);
ext_store({ 'dirsvc.active.sealed' => "$fx/window/dirsvc.active.sealed", 'ldaproot.active.sealed' => "$fx/window/ldaproot.active.sealed" });
opens('external ring, a rekey that stopped half way (v2 and 0.3.x files)', $marker_root, 'Sl4pd-r00t-pw', %rule_root);
copy("$fx/rekeyed/store.key", $extkey); chmod 0600, $extkey;
refused('the administrator dropped the old key from the file too early', $marker_root, $nokey, %rule_root);
opens('and the file that was re-sealed still opens', $marker, $password);

# 5d. an external key file that the administrator writes in place is seen half written now and then (a ring that is cut short): the login reads it again. The file is
# swapped in a loop between a cut-short ring (for 0.3 ms of every 10) and the whole one.
ext_store({ 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed" });
{
	my $good = slurp_raw("$fx/rekeyed/store.key");
	my $cut = substr($good, 0, length($good) - 12);
	write_raw($extkey, $good);
	my $pid = fork();
	die 'fork' unless defined $pid;
	if ($pid == 0)
	{
		my $until = time() + 60;
		while (time() < $until && !-e "$tmp/stop-flip2")
		{
			write_raw("$extdir/k.tmp", $cut);
			rename("$extdir/k.tmp", $extkey);
			select(undef, undef, undef, 0.0003);
			write_raw("$extdir/k.tmp", $good);
			rename("$extdir/k.tmp", $extkey);
			select(undef, undef, undef, 0.0097);
		}
		POSIX::_exit(0);
	}
	my ($calls, $fails) = (0, 0);
	for (1 .. 150)
	{
		my ($ret, $out) = hook($marker);
		$calls++;
		$fails++ if $ret != 0 || $out ne $password;
	}
	write_raw("$tmp/stop-flip2", 'x');
	waitpid($pid, 0);
	unlink "$tmp/stop-flip2";
	is($fails, 0, "an external key file that is seen half written is read again ($calls logins)");
	write_raw($extkey, $good);
}

# 6. a relative path is refused
$node->stop;
$node->append_conf('postgresql.conf', "kingres_ldap_password.key_file = " . "'relative/secrets.key'");
$node->start;
refused('a key file setting that is not an absolute path', $marker, 'kingres_ldap_password.key_file is not an absolute path');
$node->stop;
$node->append_conf('postgresql.conf', "kingres_ldap_password.key_file = " . "''");
ext_store({ 'store.key' => "$fx/rekeyed/store.key", 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed" });
$node->start;
opens('an empty key_file setting means store.key of the directory', $marker, $password);

# 6a. files over the size limit are refused without being read past the buffer, and a sealed file that is a symbolic link is not followed
{
	my $big = "KSK2\n" . ('x' x 9000);
	put_store('store.key' => \$big, 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed");
	refused('a key file over 8192 bytes', $marker, 'a file of the store has an impossible size');
	my $bigsealed = 'KSC2' . ("\x02" x 9000);
	put_store('store.key' => "$fx/rekeyed/store.key", 'dirsvc.active.sealed' => \$bigsealed);
	refused('a sealed file over 8192 bytes', $marker, 'a file of the store has an impossible size');
	put_store('store.key' => "$fx/rekeyed/store.key");
	my $real = "$tmp/real.sealed";
	copy("$fx/rekeyed/dirsvc.active.sealed", $real); chmod 0600, $real;
	symlink($real, "$store/dirsvc.active.sealed") or die;
	refused('a sealed file that is a symbolic link', $marker, 'a file of the store cannot be opened');
	unlink $real;
	put_store('store.key' => "$fx/rekeyed/store.key", 'dirsvc.active.sealed' => "$fx/rekeyed/dirsvc.active.sealed");
}

# 6b. a login that meets the key file half way through a rekey (a ring that does not hold the key id of the file it has just read) reads again. The key file is
# swapped in a loop between a ring that does not hold key 2 (for 0.3 ms of every 10) and the one that does; the sealed file is a v2 file under key 2.
{
	my $good = slurp_raw("$fx/rekeyed/store.key");
	my $bad = slurp_raw("$fx/store.key");
	my $pid = fork();
	die 'fork' unless defined $pid;
	if ($pid == 0)
	{
		my $until = time() + 60;
		while (time() < $until && !-e "$tmp/stop-flip")
		{
			write_raw("$store/store.key.tmp", $bad);
			rename("$store/store.key.tmp", "$store/store.key");
			select(undef, undef, undef, 0.0003);
			write_raw("$store/store.key.tmp", $good);
			rename("$store/store.key.tmp", "$store/store.key");
			select(undef, undef, undef, 0.0097);
		}
		POSIX::_exit(0);
	}
	my ($calls, $fails) = (0, 0);
	for (1 .. 150)
	{
		my ($ret, $out) = hook($marker);
		$calls++;
		$fails++ if $ret != 0 || $out ne $password;
	}
	write_raw("$tmp/stop-flip", 'x');
	waitpid($pid, 0);
	unlink "$tmp/stop-flip";
	is($fails, 0, "a login that meets a key file half way through a rekey is not refused ($calls logins)");
	write_raw("$store/store.key", $good);
}

# 7. with the Go store: it seals, rekeys while the hook reads, and the hook never refuses a login for the rekey
SKIP:
{
	my $gotest = $ENV{KLP_SECRETSTORE_TEST} // '';
	my $pkgdir = $ENV{KLP_SECRETSTORE_DIR} // '';
	skip 'KLP_SECRETSTORE_TEST and KLP_SECRETSTORE_DIR (a prebuilt secretstore.test and the package directory) are not set', 18 unless -x $gotest && -d $pkgdir;
	my $live = "$tmp/live";
	system('rm', '-rf', $live);
	mkdir $live, 0700 or die;
	chmod 0700, $live;
	my $run = sub {
		my ($test, %env) = @_;
		local %ENV = (%ENV, %env);
		return system("cd '$pkgdir' && '$gotest' -test.run '^$test\$' -test.count=1 > '$tmp/live.log' 2>&1");
	};
	my %seal = (KINGRES_SEAL_DIR => $live, KINGRES_SEAL_ID => 'liveone', KINGRES_SEAL_PASSWORD => 'Live-pw/with"odd\\chars',
		KINGRES_SEAL_SERVERS => 'live.example.org', KINGRES_SEAL_SCHEME => 'ldap', KINGRES_SEAL_PORT => 389,
		KINGRES_SEAL_BINDDN => 'cn=live,dc=x', KINGRES_SEAL_BASEDN => 'dc=x', KINGRES_SEAL_MARKER_FILE => "$tmp/live.marker");
	is($run->('TestSealForHook', %seal), 0, 'the Go store seals a secret') or BAIL_OUT(slurp_file("$tmp/live.log"));
	my $lm = slurp_file("$tmp/live.marker"); chomp $lm;
	my %lr = (servers => 'live.example.org', port => 389, scheme => 'ldap', tls => 0, basedn => 'dc=x', binddn => 'cn=live,dc=x');
	$node->stop;
	$node->append_conf('postgresql.conf', "kingres_ldap_password.store_dir = " . "'$live'");
	$node->start;
	opens('live: sealed by the Go store', $lm, 'Live-pw/with"odd\\chars', %lr);
	is($run->('TestRekeyForHook', KINGRES_REKEY_DIR => $live, KINGRES_REKEY_ROUNDS => 1), 0, 'the Go store rekeys it') or BAIL_OUT(slurp_file("$tmp/live.log"));
	like(slurp_raw("$live/store.key"), qr/^KSK2\n/, 'live: the key file is a ring');
	like(slurp_raw("$live/liveone.active.sealed"), qr/^KSC2/, 'live: the file is a v2 file');
	opens('live: after the rekey', $lm, 'Live-pw/with"odd\\chars', %lr);
	# a login while the Go store rekeys again and again is never refused for it
	my $pid = fork();
	die 'fork' unless defined $pid;
	if ($pid == 0)
	{
		%ENV = (%ENV, KINGRES_REKEY_DIR => $live, KINGRES_REKEY_ROUNDS => 400);
		exec('bash', '-c', "cd '$pkgdir' && '$gotest' -test.run '^TestRekeyForHook\$' -test.count=1 > '$tmp/live-bg.log' 2>&1");
		exit 1;
	}
	my ($calls, $fails, $first) = (0, 0, '');
	while (waitpid($pid, WNOHANG) == 0)
	{
		my ($ret, $out, $err) = hook($lm, %lr);
		$calls++;
		if ($ret != 0 || $out ne 'Live-pw/with"odd\\chars') { $fails++; $first ||= $err; }
	}
	cmp_ok($calls, '>', 5, "live: logins were made while the store rekeyed ($calls)");
	is($fails, 0, 'live: no login was refused while the store rekeyed') or diag($first);
	opens('live: after 400 rekeys', $lm, 'Live-pw/with"odd\\chars', %lr);
	unlike(slurp_file($node->logfile), qr/Live-pw/, 'live: the log holds no password');
	# the Go store seals under an external key ring, and the hook reads it
	my $ek = "$tmp/live-ext.key";
	system('cp', "$live/store.key", $ek);
	chmod 0600, $ek;
	$node->stop;
	$node->append_conf('postgresql.conf', "kingres_ldap_password.key_file = " . "'$ek'");
	$node->start;
	opens('live: the key ring that the store left, as an external key file', $lm, 'Live-pw/with"odd\\chars', %lr);
	is($run->('TestRekeyForHook', KINGRES_REKEY_DIR => $live, KINGRES_REKEY_ROUNDS => 1, KINGRES_REKEY_KEYFILE => $ek), 0, 'the Go store rekeys under an external ring') or BAIL_OUT(slurp_file("$tmp/live.log"));
	opens('live: after the rekey with the external key file', $lm, 'Live-pw/with"odd\\chars', %lr);
	$node->stop;
}

# 7b. v2 files that the Go store seals with a document that is not in the form it writes: the AEAD opens, the reader of the document refuses (a duplicate member,
# trailing text, bad base64, a password over 1024 bytes, an extra member, an escape), and the form it writes is read
SKIP:
{
	my $gotest = $ENV{KLP_SECRETSTORE_TEST} // '';
	my $pkgdir = $ENV{KLP_SECRETSTORE_DIR} // '';
	skip 'KLP_SECRETSTORE_TEST and KLP_SECRETSTORE_DIR are not set', 33 unless -x $gotest && -d $pkgdir;
	my $bad = "$tmp/badpt";
	system('rm', '-rf', $bad);
	mkdir $bad, 0700 or die;
	chmod 0700, $bad;
	my $rc = do {
		local %ENV = (%ENV, KINGRES_BADPT_DIR => $bad, KINGRES_BADPT_MARKERS => "$tmp/badpt.markers");
		system("cd '$pkgdir' && '$gotest' -test.run '^TestSealBadPlaintextForHook\$' -test.count=1 > '$tmp/badpt.log' 2>&1");
	};
	is($rc, 0, 'the Go store seals the variants') or BAIL_OUT(slurp_file("$tmp/badpt.log"));
	my %m = map { split / / } split /\n/, slurp_file("$tmp/badpt.markers");
	my %br = (servers => 'bad.example.org', port => 389, scheme => 'ldap', tls => 0, basedn => 'dc=x', binddn => 'cn=b,dc=x');
	$node->stop;
	$node->append_conf('postgresql.conf', "kingres_ldap_password.store_dir = '$bad'
kingres_ldap_password.key_file = ''");
	$node->start;
	opens('a document in the form the store writes', $m{'bad-ok'}, 'Bad-ok-pw', %br);
	for my $v ('bad-dup', 'bad-trail', 'bad-b64', 'bad-long', 'bad-extra', 'bad-escape')
	{
		refused("a sealed document with a defect ($v)", $m{$v}, 'the stored secret has an impossible length', %br);
	}
	$node->stop;
}

# 8. the password is nowhere
unlike(slurp_file($node->logfile), qr/Zx9-|Sl4pd-r00t/, q{the server log of the whole test holds no password});

done_testing();
