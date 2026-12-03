#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/auth-fixtures.sh
#
# The throw-away directory server and key distribution centre of the tests of phase 16 (design 7.3): an OpenLDAP with TLS (`ldaps`) and an MIT Kerberos KDC, each in
# a Docker container that listens on 127.0.0.1 only. They are test infrastructure and are never part of a package or an image of the product.
#
#   auth-fixtures.sh ldap-up DIR     start the directory; writes DIR/ldap.env (the settings file that KINGRES_TEST_LDAP_ENV names)
#   auth-fixtures.sh kdc-up DIR      start the KDC; writes DIR/kdc.env (KINGRES_TEST_KDC_ENV) and the keytab and the ticket files of the tests
#   auth-fixtures.sh down DIR        remove the containers that DIR names and DIR itself
#
# DIR must not exist. Docker must be free for it: one Docker build at a time on the machine is a rule of the project, and these containers are not builds, but the
# first start installs packages inside the container (the network is needed once per start). The base image is the one of the product images.
#
# Owner of the data in DIR: the user who runs the script. The directory holds throw-away keys and passwords for the tests, nothing else.

set -euo pipefail

IMAGE="${UBUNTU_IMAGE:-ubuntu:24.04@sha256:2198e4c65076e9cb0b3d695219df667c0e3b0072da64ca3c2648aca17dcecaf5}"
BASE_DN="dc=example,dc=org"
REALM="KINGRES.TEST"
# The prefix of the container names (a shared machine: a caller gives its own, and `down` removes only a container that carries a prefix of this script).
PREFIX="${KINGRES_FIXTURE_PREFIX:-kingres-test}"

die() { echo "auth-fixtures.sh: $*" >&2; exit 1; }
need_dir() { [ -n "${1:-}" ] || die "a directory is needed"; [ ! -e "$1" ] || die "$1 exists; run 'down $1' or give another directory"; }
rand() { head -c 18 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 20; }

# Waits until a command that runs in the container succeeds (up to 60 s).
wait_in() {
  local c="$1"; shift

  for _ in $(seq 1 60); do
    if docker exec "$c" "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  die "the container $c did not become ready: $*"
}

ldap_up() {
  local dir="$1"
  need_dir "$dir"
  mkdir -p "${dir}/tls"; chmod 0700 "$dir"
  local admin_pw svc_pw alice_pw bob_pw
  admin_pw="$(rand)"; svc_pw="$(rand)"; alice_pw="$(rand)"; bob_pw="$(rand)"

  # The certificates: a CA of its own and a server certificate that carries the address 127.0.0.1 and no host name, so that a rule that names another name must fail.
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj "/CN=kingres test CA" -keyout "${dir}/tls/ca.key" -out "${dir}/tls/ca.pem" >/dev/null 2>&1
  openssl req -newkey rsa:2048 -nodes -subj "/CN=ldap-fixture" -keyout "${dir}/tls/server.key" -out "${dir}/tls/server.csr" >/dev/null 2>&1
  printf 'subjectAltName=IP:127.0.0.1\nextendedKeyUsage=serverAuth\n' >"${dir}/tls/san.ext"
  openssl x509 -req -in "${dir}/tls/server.csr" -CA "${dir}/tls/ca.pem" -CAkey "${dir}/tls/ca.key" -CAcreateserial -days 2 -extfile "${dir}/tls/san.ext" -out "${dir}/tls/server.pem" >/dev/null 2>&1
  chmod 0644 "${dir}"/tls/*.pem; chmod 0644 "${dir}/tls/server.key"   # the key is a throw-away one and must be readable by the user of slapd in the container

  local name="${PREFIX}-ldap-$$"
  docker run -d --name "$name" -p 127.0.0.1::636 -v "${dir}/tls:/tls:ro" "$IMAGE" sleep infinity >/dev/null
  echo "$name" >"${dir}/container"
  docker exec "$name" bash -c "
    set -e
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    printf 'slapd slapd/domain string example.org\nslapd slapd/password1 password ${admin_pw}\nslapd slapd/password2 password ${admin_pw}\nslapd shared/organization string kingres test\nslapd slapd/purge_database boolean true\n' | debconf-set-selections
    apt-get install -y -qq slapd ldap-utils >/dev/null
    mkdir -p /etc/ldap/tls && cp /tls/ca.pem /tls/server.pem /tls/server.key /etc/ldap/tls/ && chown -R openldap:openldap /etc/ldap/tls
    mkdir -p /run/slapd && chown openldap:openldap /run/slapd
    slapd -h 'ldapi:///' -u openldap -g openldap
  "
  wait_in "$name" ldapsearch -Y EXTERNAL -H ldapi:/// -b cn=config -s base dn
  docker exec -i "$name" ldapmodify -Y EXTERNAL -H ldapi:/// >/dev/null <<'LDIF'
dn: cn=config
changetype: modify
replace: olcTLSCACertificateFile
olcTLSCACertificateFile: /etc/ldap/tls/ca.pem
-
replace: olcTLSCertificateFile
olcTLSCertificateFile: /etc/ldap/tls/server.pem
-
replace: olcTLSCertificateKeyFile
olcTLSCertificateKeyFile: /etc/ldap/tls/server.key
LDIF
  # The people subtree is closed to anonymous clients (they may only authenticate against it), so that a search that does not bind as the service account fails.
  docker exec -i "$name" ldapmodify -Y EXTERNAL -H ldapi:/// >/dev/null <<LDIF
dn: olcDatabase={1}mdb,cn=config
changetype: modify
add: olcAccess
olcAccess: {0}to dn.subtree="ou=people,${BASE_DN}" by dn.exact="cn=svc,${BASE_DN}" read by dn.exact="cn=admin,${BASE_DN}" manage by anonymous auth by * none
LDIF
  docker exec -i "$name" ldapadd -x -D "cn=admin,${BASE_DN}" -w "$admin_pw" -H ldapi:/// >/dev/null <<LDIF
dn: ou=people,${BASE_DN}
objectClass: organizationalUnit
ou: people

dn: cn=svc,${BASE_DN}
objectClass: simpleSecurityObject
objectClass: organizationalRole
cn: svc
userPassword: ${svc_pw}

dn: uid=alice,ou=people,${BASE_DN}
objectClass: inetOrgPerson
uid: alice
cn: alice
sn: alice
userPassword: ${alice_pw}

dn: uid=bob,ou=people,${BASE_DN}
objectClass: inetOrgPerson
uid: bob
cn: bob
sn: bob
userPassword: ${bob_pw}

dn: cn=dup one,ou=people,${BASE_DN}
objectClass: inetOrgPerson
uid: dup
cn: dup one
sn: dup
userPassword: x-dup-one

dn: cn=dup two,ou=people,${BASE_DN}
objectClass: inetOrgPerson
uid: dup
cn: dup two
sn: dup
userPassword: x-dup-two
LDIF
  # Restart with the TLS listener now that the certificates are set.
  docker exec "$name" bash -c 'kill "$(cat /run/slapd/slapd.pid)"; for i in $(seq 1 30); do [ -e /run/slapd/slapd.pid ] || break; sleep 1; done; slapd -h "ldaps://0.0.0.0:636/ ldapi:///" -u openldap -g openldap'
  wait_in "$name" ldapsearch -x -H ldapi:/// -b "$BASE_DN" -s base dn
  local port
  port="$(docker port "$name" 636/tcp | head -n1 | sed 's/.*://')"
  {
    echo "LDAP_CONTAINER=${name}"
    echo "LDAP_CA=${dir}/tls/ca.pem"
    echo "LDAP_HOST=127.0.0.1"
    echo "LDAP_PORT=${port}"
    echo "LDAP_BASE=${BASE_DN}"
    echo "LDAP_PEOPLE=ou=people,${BASE_DN}"
    echo "LDAP_SVC_DN=cn=svc,${BASE_DN}"
    echo "LDAP_SVC_PW=${svc_pw}"
    echo "LDAP_ADMIN_PW=${admin_pw}"
    echo "LDAP_ALICE_PW=${alice_pw}"
    echo "LDAP_BOB_PW=${bob_pw}"
  } >"${dir}/ldap.env"
  chmod 0600 "${dir}/ldap.env"
  echo "the directory is up: ${dir}/ldap.env (container ${name}, ldaps on 127.0.0.1:${port})"
}

kdc_up() {
  local dir="$1"
  need_dir "$dir"
  mkdir -p "$dir"; chmod 0700 "$dir"
  local name="${PREFIX}-kdc-$$"
  local alice_pw master_pw
  alice_pw="$(rand)"; master_pw="$(rand)"
  docker run -d --name "$name" -p 127.0.0.1::88/tcp "$IMAGE" sleep infinity >/dev/null
  echo "$name" >"${dir}/container"
  docker exec "$name" bash -c "
    set -e
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -qq
    apt-get install -y -qq krb5-kdc krb5-admin-server krb5-user >/dev/null
    cat >/etc/krb5.conf <<CONF
[libdefaults]
 default_realm = ${REALM}
 rdns = false
 dns_canonicalize_hostname = false
 udp_preference_limit = 1
[realms]
 ${REALM} = {
  kdc = 127.0.0.1:88
 }
CONF
    mkdir -p /var/lib/krb5kdc
    kdb5_util create -s -r ${REALM} -P '${master_pw}' >/dev/null
    kadmin.local -q 'addprinc -pw ${alice_pw} alice' >/dev/null
    kadmin.local -q 'addprinc -randkey postgres/localhost' >/dev/null
    kadmin.local -q 'ktadd -k /tmp/postgres.keytab postgres/localhost' >/dev/null
    krb5kdc
    for _ in \$(seq 1 30); do if kadmin.local -q listprincs >/dev/null 2>&1 && (exec 3<>/dev/tcp/127.0.0.1/88) 2>/dev/null; then break; fi; sleep 1; done
    printf '%s\n' '${alice_pw}' | kinit -c /tmp/alice.cc alice >/dev/null
    printf '%s\n' '${alice_pw}' | kinit -l 1s -c /tmp/alice-expired.cc alice >/dev/null
  "
  docker cp "${name}:/tmp/postgres.keytab" "${dir}/postgres.keytab"
  docker cp "${name}:/tmp/alice.cc" "${dir}/alice.cc"
  docker cp "${name}:/tmp/alice-expired.cc" "${dir}/alice-expired.cc"
  chmod 0600 "${dir}/postgres.keytab" "${dir}/alice.cc" "${dir}/alice-expired.cc"
  local port
  port="$(docker port "$name" 88/tcp | head -n1 | sed 's/.*://')"
  cat >"${dir}/krb5.conf" <<CONF
[libdefaults]
 default_realm = ${REALM}
 rdns = false
 dns_canonicalize_hostname = false
 udp_preference_limit = 1
[realms]
 ${REALM} = {
  kdc = 127.0.0.1:${port}
 }
CONF
  {
    echo "KDC_CONTAINER=${name}"
    echo "KDC_REALM=${REALM}"
    echo "KDC_KRB5_CONF=${dir}/krb5.conf"
    echo "KDC_KEYTAB=${dir}/postgres.keytab"
    echo "KDC_CC_ALICE=${dir}/alice.cc"
    echo "KDC_CC_EXPIRED=${dir}/alice-expired.cc"
  } >"${dir}/kdc.env"
  echo "the KDC is up: ${dir}/kdc.env (container ${name}, realm ${REALM}, port ${port}); the keytab ${dir}/postgres.keytab is for /etc/kingres/krb5.keytab (owner root, group kingres, mode 0640)"
}

down() {
  local dir="$1"
  [ -d "$dir" ] || die "$dir is not a directory"
  local f="${dir}/container" name
  if [ -f "$f" ]; then
    name="$(cat "$f")"
    case "$name" in "${PREFIX}"-ldap-*|"${PREFIX}"-kdc-*) docker rm -f "$name" >/dev/null 2>&1 || true ;; *) die "$f does not name a container of this script" ;; esac
  fi
  rm -rf "$dir"
  echo "removed ${dir}"
}

case "${1:-}" in
  ldap-up) ldap_up "${2:-}" ;;
  kdc-up) kdc_up "${2:-}" ;;
  down) down "${2:-}" ;;
  *) echo "usage: auth-fixtures.sh ldap-up DIR | kdc-up DIR | down DIR" >&2; exit 2 ;;
esac
