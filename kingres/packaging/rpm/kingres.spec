# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/rpm/kingres.spec
#
# The RPM of KingresDB for the RHEL family (el9, el10: AlmaLinux, Rocky Linux, RHEL) and for
# Fedora (fcNN), one spec for all targets of rpm/targets.txt and one package per
# PostgreSQL major: kingres-pg18 and kingres-pg19.  Like the Debian package it is the
# STAGED TREE that build/build.sh made, repackaged: nothing is compiled here.  The
# script make-rpm.sh assembles the package root (layout, links, unit, settings,
# documents, manual pages) and calls rpmbuild with the macros below; the spec only
# says what the package is, which files belong to it and what its scriptlets do.
#
# Macros the caller must define (rpmbuild --define "NAME VALUE"):
#   kingres_version   0.1.0 (a "-" of the source version is a "~" here: 0.2.0~rc1)
#   pg_major          18 or 19
#   pg_version        18.7, 19.0 (the PostgreSQL version of the build)
#   revision          the package revision, 1 for the first build of a version
#   pkgroot           the assembled package root (make-rpm.sh makes it)
#   optional_files    a file with the file-list lines of the optional parts (see HOOKS)
#   plpython_files, plperl_files, jit_files, devel_files
#                     the file lists of the optional packages and of kingres-pg<major>-devel (phase 16); optional_files also carries the %exclude lines of the main package
#   source_date_epoch the time of the commit built (the reproducible build)
#
# Name.  The package is "kingres-pg<major>", not "kingres" with the major in the
# version as the Debian package does: dpkg lets a version carry "+pg18", but an RPM
# version must sort sensibly and the usual way to keep two builds of one product apart is
# a name per build (PGDG: postgresql18-server).  The two names CONFLICT, so that dnf
# refuses to put the one over the other before it does anything, and both PROVIDE
# "kingres" and "kingres-pg-major = <major>" so that other packages can depend on either.
# The file is kingres-pg18-<version>-<revision><dist>.x86_64.rpm, the dist tag (.el9, .el10,
# .fc45) coming from the builder, which is a container of the target.
#
# Where the targets differ the spec says so with %%if on %%{?fedora} / %%{?rhel}; the kinds of
# difference are:
#   - library package names: none here (rpm finds the run-time dependencies itself from the
#     programs; the -devel names of the build are in builder-packages.sh)
#   - systemd macros: the same on all targets (systemd-rpm-macros)
#   - the user and group provides on Fedora (its rpm requires user(kingres) and group(kingres) of a package
#     that owns files as that user; the %pre makes them, so the package provides them)
#   - the login shell of the service user: /sbin/nologin on el9 (kept, so that the el9
#     package is the same as before the other targets were added), /usr/sbin/nologin on
#     the targets where /sbin is a link to /usr/sbin by design (el10, Fedora)
#   - SELinux: no policy module and no target-specific file context on any target (see
#     rpm/README.md, "SELinux"); the checks run per target by test-rpm-selinux.sh
#
# HOOKS for the other packages of the product (see packaging/rpm/README.md, "Other
# packages"):
#   kingres-cli       a program of the product that is not tied to a PostgreSQL major.  When
#                     build.sh stages bin/kingres-cli, make-rpm.sh links it into /usr/bin and
#                     lists the link and the manual page in the optional file list, so this
#                     package carries it.  If the project decides on a package of its own
#                     (kingres-cli), remove the "kingres-cli" lines of make-rpm.sh and add
#                     "Recommends: kingres-cli" below.
#   extensions        the bundled third-party extensions (pgvector, pg_cron, pgaudit) are part of
#                     THIS package, as in the Debian package and the image (ADR 0029): the files
#                     below /opt/kingres/extensions/<project> with links in lib/postgresql and
#                     share/postgresql/extension are in the /opt/kingres tree, and make-rpm.sh lists
#                     their licence notices, SBOMs and ABI digests under
#                     /usr/share/doc/kingres/extensions/<project>.  A target whose digests the
#                     registry does not have yet carries none.  The preload list is written by
#                     kingresd, not by a package.

%if "%{pg_major}" != "18" && "%{pg_major}" != "19"
%{error:define pg_major as 18 or 19}
%endif
%{!?kingres_version:%{error:define kingres_version}}
%{!?pg_version:%{error:define pg_version}}
%{!?revision:%{error:define revision}}
%{!?pkgroot:%{error:define pkgroot}}
%{!?optional_files:%{error:define optional_files}}
%{!?plpython_files:%{error:define plpython_files}}
%{!?plperl_files:%{error:define plperl_files}}
%{!?jit_files:%{error:define jit_files}}
%{!?devel_files:%{error:define devel_files}}

Name:           kingres-pg%{pg_major}
Version:        %{kingres_version}
Release:        %{revision}%{?dist}
Summary:        KingresDB, a distributed PostgreSQL %{pg_major} database with a panel
# KingresDB's own code is AGPL-3.0-only, PostgreSQL's code keeps the PostgreSQL License.
License:        AGPL-3.0-only AND PostgreSQL
URL:            https://github.com/KingresDB/Kingres
Vendor:         RooyeKhat Media Co
Packager:       Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
ExclusiveArch:  x86_64
BuildRequires:  systemd-rpm-macros

# One PostgreSQL major per machine: every server of a cluster runs one major, and the
# programs of one major cannot run the data directory of the other.
%if "%{pg_major}" == "18"
Conflicts:      kingres-pg19
%else
Conflicts:      kingres-pg18
%endif
Provides:       kingres = %{version}-%{release}
Provides:       kingres-pg-major = %{pg_major}
%if 0%{?fedora}
# Fedora's rpm makes a package that owns files as a user or group require "user(NAME)" and "group(NAME)"
# (the sysusers dependency generator); this package makes the user and the group in %pre, so it
# provides them itself.  The RHEL family has no such requirement, and its package stays as it was.
Provides:       user(kingres)
Provides:       group(kingres)
%endif

# Run-time libraries are found by rpm itself from the programs of the package
# (AutoReq), and they are all packages of the distribution (BaseOS and AppStream).
# The private libpq of /opt/kingres/lib, which the programs of the product find
# through their RUNPATH, must neither be provided to the system (it would shadow or
# conflict with the distribution's libpq) nor be looked for in it.
%global __provides_exclude_from ^/opt/kingres/
%global __requires_exclude ^(libpq|libecpg|libpgtypes|libecpg_compat)\\.so
Requires:       tzdata
Requires:       systemd
Requires(pre):  shadow-utils
Requires(post): systemd
Requires(posttrans): systemd
Requires(preun): systemd
Requires(postun): systemd
Recommends:     ca-certificates
Recommends:     glibc-langpack-en

# Nothing is compiled or stripped by rpmbuild: build.sh built, stripped and checked the
# tree, and a package that is the same bytes on every build must not be changed by a
# build step that depends on the builder.  No debuginfo package, no build-id links
# (the programs are stripped, as in the Debian package).
%global debug_package %{nil}
%global __os_install_post %{nil}
%global _build_id_links none
%global _missing_build_ids_terminate_build 0
# The same inputs give the same bytes.
%global source_date_epoch_from_changelog 0
%global use_source_date_epoch_as_buildtime 1
%global clamp_mtime_to_source_date_epoch 1
%global _buildhost kingres-build
%global _binary_payload w6.xzdio

%description
KingresDB is a database server based on PostgreSQL %{pg_major} (%{pg_version}), with
the kingres_columnar, kingres_ledger, kingres_shard, kingres_sketch and
kingres_timepart extensions, and kingresd, the control plane that serves the
web management panel and the REST API on every node.

One package serves each supported PostgreSQL major: kingres-pg18 and
kingres-pg19 conflict with each other, and the package refuses to be
installed over the data directory of the other major.

The package installs one self-contained tree in /opt/kingres, so it does not
interfere with the distribution's PostgreSQL packages, and one systemd
service, kingres.service. After installation the node is uninitialized and
the panel shows the first-run wizard. Client programs are on the PATH as
kingres-psql, kingres-pg_dump and so on.

%prep
# nothing: the package is the staged tree (see the header)

%build
# nothing: build/build.sh built it

%install
cp -a "%{pkgroot}/." "%{buildroot}/"

%pre
# keep one PostgreSQL major per system, then make the service
# user.  The other package is refused by the package manager (Conflicts); this refuses
# what the package manager cannot see: a data directory of the other major that stays
# after the other package was removed (a removal keeps the data), whatever the state
# of the packages.  Nothing has been unpacked when it refuses.
PG_MAJOR=%{pg_major}
DATA_DIR=/var/lib/kingres
for v in "${DATA_DIR}"/instances/*/pgdata/PG_VERSION; do
    [ -f "${v}" ] || continue
    data_major="$(sed -n '1s/^\([0-9][0-9]*\).*/\1/p' "${v}")"
    if [ -n "${data_major}" ] && [ "${data_major}" != "${PG_MAJOR}" ]; then
        cat >&2 <<EOF

kingres: refusing to install KingresDB for PostgreSQL ${PG_MAJOR}.
The data directory $(dirname "${v}") is a PostgreSQL ${data_major} cluster.

KingresDB cannot be moved between PostgreSQL majors by the package manager:
the programs of one major cannot run the data directory of another, and the
procedure that would move a cluster does not exist yet.  Nothing was changed.

  - To stay on PostgreSQL ${data_major}, install the package kingres-pg${data_major}.
  - To use PostgreSQL ${PG_MAJOR}, use a system without KingresDB data, or
    first take a logical backup (kingres-pg_dump) and remove the data by hand
    (see "Removing everything" in /usr/share/doc/kingres/README.rpm).

EOF
        exit 1
    fi
done
getent group kingres >/dev/null || groupadd -r kingres
getent passwd kingres >/dev/null || \
%if 0%{?rhel} == 9
    useradd -r -g kingres -d /var/lib/kingres -M -s /sbin/nologin -c "KingresDB server" kingres
%else
    useradd -r -g kingres -d /var/lib/kingres -M -s /usr/sbin/nologin -c "KingresDB server" kingres
%endif
# The sealed store of the secrets is a directory that root makes and owns the mode of: a symbolic link there (planted by the service account, which owns
# /var/lib/kingres) would be followed by the chown and chmod of the file list, so it is removed first (review of 2026-12-03).
[ ! -L /var/lib/kingres/secrets ] || rm -f /var/lib/kingres/secrets
# Does the package that is being replaced already have the socket of the upgrade helper (phase 19)?  A server upgraded from a version without it gets the socket
# enabled by the post-install script; one that had it keeps what the administrator made of it (the file of /run goes there).
if [ "$1" -ge 2 ] && [ -e /usr/lib/systemd/system/kingres-upgrade.socket ]; then : >/run/kingres-upgrade-had-socket 2>/dev/null || :; fi
# The state of the service for %posttrans (phase 16, design 3.3): the restart of an upgrade happens once, after the whole transaction, so that the optional
# packages of the same transaction are installed when the server restarts. One word: install (a first installation), active or stopped (an upgrade of a running
# service or of one that was stopped on purpose). Written only where systemd runs (a container build or an --installroot has none and starts nothing).
# More exactly: only where the systemd that runs is the one of THIS system: a container build or an --installroot has none, and an --installroot on a host
# that runs systemd (its root is not the root of process 1) must not write a marker on the host or act on the host's service.
# The state is install (a first installation), active (an upgrade of a running service, also one that is still starting), failed (an upgrade of a service that
# failed: the new programs restart it) or stopped (an upgrade of a service that was stopped on purpose).
rm -f /run/kingres-rpm-state
kingres_host_systemd=0
if [ -d /run/systemd/system ] && [ "$(stat -c %d:%i / 2>/dev/null)" = "$(stat -L -c %d:%i /proc/1/root 2>/dev/null)" ]; then kingres_host_systemd=1; fi
if [ "${kingres_host_systemd}" -eq 1 ]; then
    if [ "$1" -eq 1 ]; then
        echo install >/run/kingres-rpm-state
    else
        case "$(systemctl is-active kingres.service 2>/dev/null)" in
            active|activating|reloading) echo active >/run/kingres-rpm-state ;;
            failed) echo failed >/run/kingres-rpm-state ;;
            *) echo stopped >/run/kingres-rpm-state ;;
        esac
    fi
fi
exit 0

%post
# Enable the unit and start it (restart on an upgrade), the way the Debian package does.
# The data directory, the owners and the modes come from the file list.
if [ "$1" -eq 1 ]; then
    systemctl enable kingres.service >/dev/null 2>&1 || :
fi
# The keys that this package ships are written down for the upgrade helper (ADR 0039).  The helper may be the process that runs this script and holds its lock:
# the command takes none and only creates files that do not exist.  Its failure must not fail the install (the helper records the keys at its next request).
/opt/kingres/bin/kingres-upgrade-helper keys record-shipped >/dev/null 2>&1 || :
# The socket of the upgrade helper: enabled on a first installation and on an upgrade from a version that did not have it; never stopped here (the
# helper can be the process that runs this script), see below for the start.
if [ "$1" -eq 1 ] || [ ! -e /run/kingres-upgrade-had-socket ]; then
    systemctl enable kingres-upgrade.socket >/dev/null 2>&1 || :
fi
rm -f /run/kingres-upgrade-had-socket
kingres_host_systemd=0
if [ -d /run/systemd/system ] && [ "$(stat -c %d:%i / 2>/dev/null)" = "$(stat -L -c %d:%i /proc/1/root 2>/dev/null)" ]; then kingres_host_systemd=1; fi
if [ "${kingres_host_systemd}" -eq 1 ]; then
    systemctl daemon-reload >/dev/null 2>&1 || :
    # The socket of the upgrade helper: a first installation starts it; an upgrade restarts it so that a changed unit file reaches the running system, but only when no
    # instance kingres-upgrade@*.service is active (a restart would cut the connection of the helper that runs this very script; then a note is left in /run and the
    # new unit applies at the next start of the socket or the next boot); a socket that the administrator disabled stays stopped.
    if systemctl is-enabled --quiet kingres-upgrade.socket 2>/dev/null; then
        if [ "$1" -eq 1 ]; then
            systemctl start kingres-upgrade.socket >/dev/null 2>&1 || :
        elif [ -n "$(systemctl list-units --no-legend --state=active,activating 'kingres-upgrade@*.service' 2>/dev/null)" ]; then
            : >/run/kingres-upgrade-socket-restart-pending || :
            echo "kingres: kingres-upgrade.socket is not restarted now (an upgrade helper instance is running); a changed unit applies at its next start or at the next boot" >&2
        else
            rm -f /run/kingres-upgrade-socket-restart-pending
            systemctl restart kingres-upgrade.socket >/dev/null 2>&1 || :
        fi
    fi
    # The start of a first installation and the restart of an upgrade are in %posttrans (below): they happen once, after every package of the transaction is
    # installed, so that the optional packages of the same transaction are there when the server starts.
fi
if [ "$1" -eq 1 ]; then
    cat <<'EOF'

KingresDB is installed.  The node is uninitialized: open the panel on this
server at http://127.0.0.1:8091/ and enter the one-time setup token, which is
in /var/lib/kingres/setup-token (readable by root and the kingres user):

    sudo cat /var/lib/kingres/setup-token

EOF
fi
exit 0

%preun
# Stop and disable the service when the package is erased (not on an upgrade: the
# post-install scriptlet of the new package restarts it).  The data, the settings and the user stay.
%systemd_preun kingres.service
%systemd_preun kingres-upgrade.socket

%postun
# Nothing is deleted here, on purpose: RPM has no "purge".  The data directory
# (every database of the node), the user and the group stay after an erase; see
# "Removing everything" in /usr/share/doc/kingres/README.rpm.  A settings file
# that you changed is kept as kingresd.json.rpmsave / kingresd.env.rpmsave.
%systemd_postun kingres.service
%systemd_postun kingres-upgrade.socket

%posttrans
# The start or the restart of the service, once, after the whole transaction (phase 16, design 3.3).  %pre wrote the state: install starts the service, active
# restarts it (new server programs must not run under an old postmaster; the unit shuts the database down and starts it), failed restarts a service that had failed, stopped leaves a service that was stopped
# on purpose stopped.  No marker (a transaction of the optional packages alone, or a build root without systemd) does nothing: an optional package never touches the
# service.  The marker is removed whatever it said.
if [ -f /run/kingres-rpm-state ]; then
    state="$(cat /run/kingres-rpm-state 2>/dev/null || :)"
    rm -f /run/kingres-rpm-state
    if [ -d /run/systemd/system ] && [ "$(stat -c %d:%i / 2>/dev/null)" = "$(stat -L -c %d:%i /proc/1/root 2>/dev/null)" ]; then
        case "${state}" in
            install) systemctl start kingres.service >/dev/null 2>&1 || : ;;
            active)  systemctl try-restart kingres.service >/dev/null 2>&1 || : ;;
            failed)  systemctl restart kingres.service >/dev/null 2>&1 || : ;;
        esac
    fi
fi
exit 0

# ---- the optional packages and the development package (phase 16; packages.manifest) ----
# They depend on the main package at the EXACT version and release, so that a module and the server it loads into are one build; the package manager refuses a single
# main file over them. They have no scriptlets: PostgreSQL loads a module on first use, so installing or removing one never touches the service.
%package plpython
Summary:        PL/Python (plpython3u) for KingresDB, an untrusted procedural language
Requires:       kingres-pg%{pg_major} = %{version}-%{release}
%if "%{?plpython_requires}" != ""
Requires:       %{plpython_requires}
%endif

%description plpython
The PL/Python language module of KingresDB and the transform modules built with it. The language is untrusted: only a
superuser creates a function in it, and the code runs with the rights of the server's service user. KingresDB lets only
kingres_admin switch it on, with a confirmation and a reason that are audited. Install it, with the same version as
kingres-pg%{pg_major}, on every server of a cluster that uses it, and drop the extension in the databases before you
remove it. It needs no restart of the service.

%package plperl
Summary:        PL/Perl (plperl and plperlu) for KingresDB, procedural languages
Requires:       kingres-pg%{pg_major} = %{version}-%{release}
%if "%{?plperl_requires}" != ""
Requires:       %{plperl_requires}
%endif
# The modules that PL/Perl loads when it runs (strict, warnings, utf8, and for the trusted language Safe and Opcode) are not named by a library dependency.
Requires:       perl-interpreter

%description plperl
The PL/Perl language modules of KingresDB (the trusted plperl and the untrusted plperlu) and the transform modules built
with them. plperlu is untrusted: only a superuser creates a function in it, and the code runs with the rights of the
server's service user. KingresDB lets only kingres_admin switch either language on, with a confirmation and a reason
that are audited. Install it, with the same version as kingres-pg%{pg_major}, on every server of a cluster that uses it, and
drop the extension in the databases before you remove it. It needs no restart of the service.

%package jit
Summary:        JIT compilation (LLVM) for KingresDB
Requires:       kingres-pg%{pg_major} = %{version}-%{release}
%if "%{?jit_requires}" != ""
Requires:       %{jit_requires}
%endif

%description jit
The LLVM JIT provider of KingresDB (llvmjit.so and its types file; the meson build of PostgreSQL makes no bitcode, so the
provider compiles expressions and tuple deforming but does not inline server functions). With this package a server can compile them for long, expensive queries when jit is
on; KingresDB sets jit off in its managed configuration and an administrator switches it on. Without the package the
setting has no effect. It needs no restart of the service.

%package devel
Summary:        Headers and the build kit (PGXS) for KingresDB extensions
Requires:       kingres-pg%{pg_major} = %{version}-%{release}
Provides:       kingres-dev = %{version}-%{release}
Recommends:     gcc
Recommends:     make

%description devel
The server and libpq headers, the pkg-config files, the PGXS kit (Makefile.global, pgxs.mk and the makefile fragments),
libpq.so and the static libraries of libpgcommon and libpgport of KingresDB, so that an extension that is not part of
KingresDB can be built against it: make PG_CONFIG=/opt/kingres/bin/pg_config with_llvm=no. It needs a compiler and
make, which it does not install. Pass with_llvm=no unless the jit package and clang of the same LLVM version are
installed.

%files plpython -f %{plpython_files}
%defattr(-,root,root,-)

%files plperl -f %{plperl_files}
%defattr(-,root,root,-)

%files jit -f %{jit_files}
%defattr(-,root,root,-)

%files devel -f %{devel_files}
%defattr(-,root,root,-)

%files -f %{optional_files}
%defattr(-,root,root,-)
/opt/kingres
%{_unitdir}/kingres.service
%{_unitdir}/kingres-upgrade.socket
%{_unitdir}/kingres-upgrade@.service
%{_tmpfilesdir}/kingres-wal.conf
%dir %attr(0755,root,root) /etc/kingres
%config(noreplace) %attr(0644,root,root) /etc/kingres/kingresd.json
%config(noreplace) %attr(0600,root,root) /etc/kingres/kingresd.env
%config(noreplace) %attr(0644,root,root) /etc/pam.d/kingres
# The node's state.  Owned by the service user, not readable by others: it holds the
# setup token, the certificate authority key and the databases.  The directory is
# listed so that rpm makes it with the right owner and label; what is inside is not.
%dir %attr(0750,kingres,kingres) /var/lib/kingres
# The sealed store of the secrets that kingresd hands to a server process (phase 16): owner only, outside every instance directory and every backup of the data.
# Only the directory is listed; the key and the sealed files are made by kingresd and are never owned or verified by the package.
%dir %attr(0700,kingres,kingres) /var/lib/kingres/secrets
%dir /usr/share/doc/kingres
%license /usr/share/doc/kingres/AGPL-3.0.txt
%license /usr/share/doc/kingres/copyright
%doc /usr/share/doc/kingres/README.rpm
%doc /usr/share/doc/kingres/DEPENDENCIES.control-plane.md
%doc /usr/share/doc/kingres/DEPENDENCIES.web.md
/usr/share/doc/kingres/BUILD-INFO
%{_bindir}/kingres-psql
%{_bindir}/kingres-pg_dump
%{_bindir}/kingres-pg_dumpall
%{_bindir}/kingres-pg_restore
%{_bindir}/kingres-pg_basebackup
%{_bindir}/kingres-pg_isready
%{_bindir}/kingres-pg_config
%{_bindir}/kingresd
%{_mandir}/man1/kingres-pg_*.1*
%{_mandir}/man1/kingres-psql.1*
%{_mandir}/man8/kingresd.8*

%changelog
* Sat Nov 28 2026 Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com> - %{version}-%{release}
- First RPM packaging of KingresDB for PostgreSQL %{pg_major} (%{pg_version}), for the
%if 0%{?fedora}
  Fedora %{fedora}: the PostgreSQL based server with the kingres_columnar, kingres_ledger,
%else
  RHEL %{rhel} family: the PostgreSQL based server with the kingres_columnar, kingres_ledger,
%endif
  kingres_shard, kingres_sketch and kingres_timepart extensions, kingresd with the
  embedded management panel, kingres-watchdog, kingres-verify and the kingres.service unit.
- One package per PostgreSQL major, kingres-pg18 and kingres-pg19, which conflict.
- KingresDB's own code is under AGPL-3.0-only; the PostgreSQL files keep the PostgreSQL
  License (see the copyright file).
