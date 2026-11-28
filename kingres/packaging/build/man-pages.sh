# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
# shellcheck shell=bash
#
# kingres/packaging/build/man-pages.sh
#
# The one short manual page per command on the PATH, shared by the Debian package
# (deb/build-deb.sh) and the RPM (rpm/make-rpm.sh), so that the two say the same.
# Sourced, not run.
#
#   write_man_pages ROOT VERSION PG_MAJOR PG_PREFIX README_FILE
#
#   ROOT         the package root; the pages are written under ROOT/usr/share/man
#   VERSION      the KingresDB version, for the page footer
#   PG_MAJOR     the PostgreSQL major, named in the pages of the clients
#   PG_PREFIX    the installation prefix inside the package (/opt/kingres)
#   README_FILE  the path of the package's own README, named in the pages (for example
#                /usr/share/doc/kingres/README.Debian)
#
# The clients are the PostgreSQL programs of the same name; their full reference is the
# PostgreSQL manual. The page of kingres-verify is removed when the program is not in the
# tree. The page of kingres-cli likewise.

write_man_pages() {
    local root="$1" version="$2" pg_major="$3" prefix="$4" readme="$5" c
    man_page() { # man_page NAME SECTION SUMMARY TEXT
        local name="$1" sec="$2" summary="$3" text="$4"
        local dir="${root}/usr/share/man/man${sec}"
        mkdir -p "${dir}"
        {
            printf '.TH %s %s "KingresDB" "KingresDB %s"\n' "$(echo "${name}" | tr '[:lower:]' '[:upper:]')" "${sec}" "${version}"
            printf '.SH NAME\n%s \\- %s\n' "${name}" "${summary}"
            printf '.SH DESCRIPTION\n%s\n' "${text}"
            printf '.SH FILES\n%s/share/BUILD-INFO\n.br\n%s\n' "${prefix}" "${readme}"
            printf '.SH AUTHOR\nRooyeKhat Media Co\n'
        } | sed -e 's/\\-/-/g' -e 's/-/\\-/g' | gzip -9n >"${dir}/${name}.${sec}.gz"
    }
    for c in psql pg_dump pg_dumpall pg_restore pg_basebackup pg_isready pg_config; do
        man_page "kingres-${c}" 1 "the PostgreSQL ${c} program of KingresDB" \
"This is ${c} of PostgreSQL ${pg_major}, installed in ${prefix}/bin/${c} and available under this name so that it does not collide with the distribution's PostgreSQL packages. Its options and behaviour are those of ${c} in the PostgreSQL ${pg_major} documentation."
    done
    man_page kingresd 8 "the KingresDB node service: management panel, REST API and instance manager" \
"kingresd serves the web management panel and the REST API on one port (default 127.0.0.1:8091). It is started by the systemd unit kingres.service as the user kingres. Settings come from a JSON file (option -config, default /etc/kingres/kingresd.json), from environment variables KINGRES_* (see /etc/kingres/kingresd.env) and from command-line options, in increasing precedence. Run kingresd -h for the list. While the node is uninitialized, the one-time setup token is in /var/lib/kingres/setup-token."
    man_page kingres-cli 1 "command-line client of the KingresDB REST API" \
"kingres-cli signs in to a KingresDB server and runs the operations of its REST API: cluster status, servers, databases, tables, rebalance, failover, tasks, alerts, configuration, ledger, export and import, audit and roles. Start with kingres-cli login --url https://HOST:8091 --ca-file CA.pem, then kingres-cli help. Output is a table, or JSON with --json. The password is read from a file, from KINGRES_PASSWORD or from a prompt, never from an argument; the session token is kept in the file kingres/cli.json of the user config directory (mode 0600). Exit codes: 0 success, 2 usage, 3 cannot connect, 4 not signed in, 5 not allowed, 6 not found, 7 conflict, 8 rejected, 9 server unavailable, 10 task failed, 11 wait timeout, 12 interrupted; kingres-cli help lists them. The full guide is the operator guide of KingresDB."
    man_page kingres-verify 1 "verify the tamper-evident ledger of KingresDB without trusting the database" \
"kingres-verify checks the digests and inclusion proofs of the kingres_ledger extension independently of the server. Run kingres-verify --help for its commands. This copy came with the package and is for convenience only: an auditor must not rely on a verifier that came from the cluster it is meant to check. Get the verifier from the source repository at a release tag or from the release files, and check it with kingres-verify release verify (see the README of the verifier)."
    if [ ! -x "${root}${prefix}/bin/kingres-cli" ]; then
        rm -f "${root}/usr/share/man/man1/kingres-cli.1.gz"
    fi
    if [ ! -x "${root}${prefix}/bin/kingres-verify" ]; then
        rm -f "${root}/usr/share/man/man1/kingres-verify.1.gz"
    fi
}
