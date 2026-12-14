    # enabled on a first installation only ($1 is 1): an upgrade keeps what the administrator made of the socket (a socket they disabled stays disabled and stopped)
    if [ "$1" -eq 1 ]; then
        systemctl enable kingres-cdc.socket >/dev/null 2>&1 || :
    fi
    if systemctl is-enabled --quiet kingres-cdc.socket 2>/dev/null; then
        systemctl start kingres-cdc.socket >/dev/null 2>&1 || :
    fi
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/cdc/kingres-cdc.spec
#
# The optional RPM kingres-pg<major>-cdc of phase 25 (design section 13) for el9, el10, fc44 and fc45: the runner and the
# jars of the lock file, the bundled Java runtime (unmodified, nothing is stripped or re-written), the launcher, the units,
# the driver script and the notices.  It is the same tree as the Debian package kingres-cdc; build-cdc-rpm.sh assembles the
# package root and calls rpmbuild with the macros below.  It depends on the main package at exactly the same version and
# release and on no Java package of the distribution.
#
# Macros: kingres_version, pg_major, revision, pkgroot (the assembled package root), source_date_epoch.
%{!?kingres_version:%{error:define kingres_version}}
%{!?pg_major:%{error:define pg_major}}
%{!?revision:%{error:define revision}}
%{!?pkgroot:%{error:define pkgroot}}

Name:           kingres-pg%{pg_major}-cdc
Version:        %{kingres_version}
Release:        %{revision}%{?dist}
Summary:        KingresDB change data capture from MySQL, MariaDB, SQL Server, Oracle and DB2
License:        AGPL-3.0-only AND Apache-2.0 AND GPL-2.0-only WITH Classpath-exception-2.0 AND BSD-3-Clause AND MIT
URL:            https://github.com/KingresDB/Kingres
Vendor:         RooyeKhat Media Co
Packager:       Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
ExclusiveArch:  x86_64
BuildRequires:  systemd-rpm-macros

Requires:       kingres-pg%{pg_major} = %{version}-%{release}
Requires(pre):  shadow-utils
Requires(post): systemd
Requires(preun): systemd
Requires(postun): systemd
# The runtime is bundled and runs by absolute path; nothing the tree carries is provided to or required from the system.
AutoReqProv:    no
Requires:       /bin/sh

%global debug_package %{nil}
%global __os_install_post %{nil}
%global _build_id_links none
%global _missing_build_ids_terminate_build 0
%global source_date_epoch_from_changelog 0
%global use_source_date_epoch_as_buildtime 1
%global clamp_mtime_to_source_date_epoch 1
%global _buildhost kingres-build
%global _binary_payload w6.xzdio

%description
The runner of phase 25: a Java program around Debezium that reads the change log of another database and hands it to
kingresd.  The package carries its own Java runtime (Eclipse Temurin, unmodified) under /opt/kingres-cdc/jre and uses
nothing of the distribution's Java.  The JDBC drivers of Oracle, IBM Db2 and MySQL are not part of it; add them with
kingres-cdc-driver.  It installs an inert socket unit; nothing runs until the feature is switched on.

%prep
%build

%install
rm -rf %{buildroot}
mkdir -p %{buildroot}
cp -a %{pkgroot}/. %{buildroot}/

%pre
getent group kingres-cdc >/dev/null || groupadd -r kingres-cdc
getent passwd kingres-cdc >/dev/null || useradd -r -g kingres-cdc -M -d /nonexistent -s /sbin/nologin kingres-cdc
exit 0

%post
install -d -m 0755 -o root -g root /opt/kingres-cdc/drivers /opt/kingres-cdc/drivers/oracle /opt/kingres-cdc/drivers/db2 /opt/kingres-cdc/drivers/mysql
[ -f /opt/kingres-cdc/drivers.manifest ] || install -m 0644 -o root -g root /dev/null /opt/kingres-cdc/drivers.manifest
if [ -d /run/systemd/system ]; then
    systemctl daemon-reload >/dev/null 2>&1 || :
    systemctl enable kingres-cdc.socket >/dev/null 2>&1 || :
    systemctl start kingres-cdc.socket >/dev/null 2>&1 || :
fi
exit 0

%preun
# $1 is 0 on removal and 1 on upgrade; a runner process is something a script cannot judge for an upgrade
if [ "$1" = 0 ] && [ -d /run/systemd/system ]; then
    if systemctl list-units --no-legend 'kingres-cdc@*.service' 2>/dev/null | grep -q .; then
        echo "kingres-cdc: a runner is running; stop the mirror that uses it first" >&2
        exit 1
    fi
    systemctl stop kingres-cdc.socket >/dev/null 2>&1 || :
    systemctl disable kingres-cdc.socket >/dev/null 2>&1 || :
fi
exit 0

%postun
if [ "$1" = 0 ]; then
    # the state is a cache; the drivers the administrator added and their manifest stay, as with the Debian package on remove (L7)
    rm -rf /var/lib/kingres-cdc
fi
[ -d /run/systemd/system ] && systemctl daemon-reload >/dev/null 2>&1 || :
exit 0

%files
%defattr(-,root,root,-)
/opt/kingres-cdc
%config(noreplace) /etc/kingres/cdc-runner.conf
/usr/lib/systemd/system/kingres-cdc.socket
/usr/lib/systemd/system/kingres-cdc@.service
%doc /usr/share/doc/kingres-cdc

%changelog
* Sat Dec 12 2026 Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com> - %{version}-%{revision}
- The optional package of phase 25.
