# contrib/kingres_ldap_password/t/002_ldap_login.pl
#
# A real login through ldap_password_hook, against a throw-away OpenLDAP server (the helper of src/test/ldap, in the tree of the server). Needs a server built with
# LDAP (with_ldap=yes), slapd and ldap-utils on the machine and PG_TEST_EXTRA=ldap, as the tests of src/test/ldap do; otherwise it is skipped. It also needs the
# module built for the in-tree run (meson test, or make check in contrib/kingres_ldap_password).
#
# What is checked: pg_hba.conf carries only the reference; a search-and-bind login succeeds with the password of the service account that the hook reads from the
# sealed store; a failed login (a wrong user password; an unusable reference) writes the matched pg_hba.conf line to the log, and neither that line nor any other
# line of the log, nor pg_hba_file_rules, nor pg_stat_activity, nor the process titles hold the password of the service account.
#
# Portions Copyright (c) 2026, RooyeKhat Media Co
# SPDX-License-Identifier: AGPL-3.0-only

use strict;
use warnings FATAL => 'all';

use FindBin;
use File::Copy;
use File::Basename;
use PostgreSQL::Test::Utils;
use PostgreSQL::Test::Cluster;
use Test::More;

# the helper of the tests of the server for LDAP. LdapServer.pm has an INIT block, so it must be loaded at compile time (use), not with require at run time
my $ldapdir;
BEGIN
{
	for my $d ($ENV{LDAP_TEST_DIR}, "$FindBin::RealBin/../../../src/test/ldap", ($ENV{top_srcdir} ? "$ENV{top_srcdir}/src/test/ldap" : ()))
	{
		next unless defined $d && -f "$d/LdapServer.pm";
		$ldapdir = $d;
		last;
	}
	plan skip_all => 'src/test/ldap/LdapServer.pm is not at hand (set LDAP_TEST_DIR)' unless defined $ldapdir;
	unshift @INC, $ldapdir;
}
use LdapServer;
plan skip_all => 'the module is not built for Windows' if $PostgreSQL::Test::Utils::windows_os;
no warnings 'once';    # the variables of LdapServer.pm, which is loaded at run time
plan skip_all => 'LDAP not supported by this build' unless ($ENV{with_ldap} // '') eq 'yes';
plan skip_all => 'Potentially unsafe test LDAP not enabled in PG_TEST_EXTRA' unless ($ENV{PG_TEST_EXTRA} // '') =~ /\bldap\b/;

plan skip_all => $LdapServer::setup_error unless $LdapServer::setup;

# The secret is bound to the rule (the tuple of the file must be the one the matched rule describes, and the port of the directory is known only now), so the
# store is made when the test runs, by the Go code of the secret store: KLP_CP_DIR is kingres/control-plane (Go on the PATH), as for the cluster tests.
plan skip_all => 'KLP_CP_DIR (kingres/control-plane, to seal the secret with the Go store) is not set' unless ($ENV{KLP_CP_DIR} // '') ne '' && -d $ENV{KLP_CP_DIR};
my $ldap_rootpw = 'Sl4pd-r00t-pw';

my $tmp = PostgreSQL::Test::Utils::tempdir;
my $store = "$tmp/secrets";

note "setting up the LDAP server";
my $ldap = LdapServer->new($ldap_rootpw, 'users');    # no anonymous search
$ldap->ldapadd_file("$ldapdir/authdata.ldif");
$ldap->ldapsetpw('uid=test1,dc=example,dc=net', 'secret1');
my ($ldap_server, $ldap_port, $ldap_basedn, $ldap_rootdn) = $ldap->prop(qw(server port basedn rootdn));

my $marker;
{
	local $ENV{KINGRES_SEAL_DIR} = $store;
	local $ENV{KINGRES_SEAL_ID} = 'ldaproot';
	local $ENV{KINGRES_SEAL_PASSWORD} = $ldap_rootpw;
	local $ENV{KINGRES_SEAL_SERVERS} = $ldap_server;
	local $ENV{KINGRES_SEAL_SCHEME} = 'ldap';
	local $ENV{KINGRES_SEAL_PORT} = $ldap_port;
	local $ENV{KINGRES_SEAL_BINDDN} = $ldap_rootdn;
	local $ENV{KINGRES_SEAL_BASEDN} = $ldap_basedn;
	local $ENV{KINGRES_SEAL_MARKER_FILE} = "$tmp/marker";
	my $rc = system("cd '$ENV{KLP_CP_DIR}' && go test -count=1 -run '^TestSealForHook\$' ./internal/secretstore > '$tmp/seal.log' 2>&1");
	is($rc, 0, 'the secret is sealed by the Go store') or BAIL_OUT(slurp_file("$tmp/seal.log"));
	$marker = slurp_file("$tmp/marker");
	chomp $marker;
}

note "setting up the PostgreSQL instance";
my $node = PostgreSQL::Test::Cluster->new('node');
$node->init;
$node->append_conf('postgresql.conf', qq{
log_connections = all
log_min_messages = debug2
shared_preload_libraries = 'kingres_ldap_password'
kingres_ldap_password.store_dir = '$store'
});
$node->start;
$node->safe_psql('postgres', 'CREATE USER test1 SUPERUSER;');

# The rule has no ldapscheme and no ldaptls: the scheme is ldap, without startTLS (the renderer of kingresd never writes such a rule; PostgreSQL accepts it), and
# the secret was sealed for that scheme (KINGRES_SEAL_SCHEME above).
sub set_hba
{
	my ($bindpw) = @_;
	unlink($node->data_dir . '/pg_hba.conf');
	$node->append_conf('pg_hba.conf',
		qq{local all all ldap ldapserver=$ldap_server ldapport=$ldap_port ldapbasedn="$ldap_basedn" ldapbinddn="$ldap_rootdn" ldapbindpasswd="$bindpw"});
	$node->restart;
}

# 1. the reference is the password of the service account
set_hba($marker);
unlike(slurp_file($node->data_dir . '/pg_hba.conf'), qr/\Q$ldap_rootpw\E/, 'pg_hba.conf does not hold the password');
like(slurp_file($node->data_dir . '/pg_hba.conf'), qr/ldapbindpasswd="kingres-ldap-ref:1:ldaproot:/, 'pg_hba.conf holds the reference');
$ENV{PGPASSWORD} = 'secret1';
$node->connect_ok('user=test1', 'search+bind login succeeds with the password that the hook gives',
	log_like => [qr/connection authenticated: identity="uid=test1,dc=example,dc=net" method=ldap/]);

# 2. a failed login writes the line of pg_hba.conf to the log, and the line holds the reference only
$ENV{PGPASSWORD} = 'wrong';
$node->connect_fails('user=test1', 'a wrong user password fails');
my $log = slurp_file($node->logfile);
like($log, qr/Connection matched file .*pg_hba\.conf.*ldapbindpasswd/, 'the failed login logs the matched line of pg_hba.conf');
like($log, qr/\Q$marker\E/, 'the line holds the reference');
unlike($log, qr/\Q$ldap_rootpw\E/, 'the log does not hold the password of the service account');

# 2b. the reference is bound to the rule: the same reference on a rule that points to another directory port is refused by the hook
{
	unlink($node->data_dir . '/pg_hba.conf');
	my $other = $ldap_port + 1;
	$node->append_conf('pg_hba.conf',
		qq{local all all ldap ldapserver=$ldap_server ldapport=$other ldapbasedn="$ldap_basedn" ldapbinddn="$ldap_rootdn" ldapbindpasswd="$marker"});
	$node->restart;
	$ENV{PGPASSWORD} = 'secret1';
	$node->connect_fails('user=test1', 'the reference copied onto a rule for another port fails');
	like(slurp_file($node->logfile), qr/could not be used: the stored secret is for another destination than the rule/, 'and the log says it is another destination');
}

# 3. an unusable reference ends the login with a fixed reason, never an anonymous bind
my $bad = $marker; $bad =~ s/[0-9a-f]{32}$/00000000000000000000000000000000/;
set_hba($bad);
$ENV{PGPASSWORD} = 'secret1';
$node->connect_fails('user=test1', 'a reference of another destination fails');
$log = slurp_file($node->logfile);
like($log, qr/could not be used: the stored secret is for another destination than the rule/, 'the log gives the fixed reason');
unlike($log, qr/\Q$ldap_rootpw\E/, 'the log still does not hold the password');

# 4. the password is nowhere else (every rule is an LDAP rule, so the queries are made as the directory user test1, a superuser, with PGPASSWORD)
set_hba($marker);
$node->connect_ok('user=test1', 'the login works again');
my $views = $node->safe_psql('postgres', q{SELECT coalesce(string_agg(options::text, ' '), '') FROM pg_hba_file_rules}, extra_params => ['--username', 'test1']);
unlike($views, qr/\Q$ldap_rootpw\E/, 'pg_hba_file_rules does not hold the password');
like($views, qr/kingres-ldap-ref/, 'pg_hba_file_rules shows the reference');
unlike($node->safe_psql('postgres', q{SELECT coalesce(string_agg(query, ' '), '') FROM pg_stat_activity}, extra_params => ['--username', 'test1']), qr/\Q$ldap_rootpw\E/, 'pg_stat_activity does not hold the password');
unlike(`ps -eo args`, qr/\Q$ldap_rootpw\E/, 'no process title holds the password');
unlike(slurp_file($node->logfile), qr/\Q$ldap_rootpw\E/, 'and the whole log never holds it');

done_testing();
