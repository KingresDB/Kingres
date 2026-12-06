<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres_ldap_password

A preload library that gives the bind password of an LDAP search-and-bind rule to the server at login, so that `pg_hba.conf` carries only a reference (`ldapbindpasswd="kingres-ldap-ref:1:<name>:<digits>"`) and never the password. It sets `ldap_password_hook` of PostgreSQL (no core patch), reads the sealed secret that `kingresd` writes in the secret store directory, and wipes the password when the authentication ends. It is not an extension (no control file, no SQL).

- Design, file format, failure reasons, upgrade and what stays exposed: [kingres/docs/design/ldap-password-hook-0.3.1.md](../../kingres/docs/design/ldap-password-hook-0.3.1.md).
- Setting: `kingres_ldap_password.store_dir` (set by `kingresd` in the managed file; `PGC_POSTMASTER`). Load it through `shared_preload_libraries`.
- Build: meson builds it with the other contrib modules where the build has OpenSSL (not on Windows); the `Makefile` builds it with PGXS (`kingres/dev/ext.sh kingres_ldap_password ...`). One source for PostgreSQL 18 and 19: `src/pg_compat.h` is the only file that knows the major.
- Tests: `t/001_hook.pl` needs the module built with `make KLP_CPPFLAGS=-DKLP_TEST_FUNCS` (adds `klp_test_hook`, the function that the server calls, with a failure as an ERROR of the call); it runs on any build, with or without LDAP, on a fixture written by `secretstore` (`t/fixture`, remade with `KINGRES_WRITE_FIXTURE=<dir> go test ./internal/secretstore -run TestWriteHookFixture` from `kingres/control-plane`). `t/002_ldap_login.pl` is a real login against OpenLDAP and needs a server built with LDAP, `slapd`, `ldap-utils` and `PG_TEST_EXTRA=ldap`.
