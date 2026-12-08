# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/witness/packaging/rpm/kingres-witness.spec
#
# The RPM of kingres-witness for the RHEL family and Fedora, the counterpart of packaging/deb.  Like the Debian package it
# repackages a binary that scripts/build-one.sh made; nothing is compiled here.  build-rpm.sh calls rpmbuild with the macros:
#
#   witness_version   0.1.0 (a "-" of the source version is a "~" here)
#   revision          the package revision, 1 for the first build of a version
#   pkgroot           the assembled package root (build-rpm.sh makes it: the same files as the Debian package)
#   source_date_epoch the time of the commit built
#
# The service is NOT enabled or started by the package (the key and the configuration come first), and the key file and the
# state are never removed by an uninstall: losing either means a new witness.  The unit is the one of the Debian package.

%{!?witness_version:%{error:define witness_version}}
%{!?revision:%{error:define revision}}
%{!?pkgroot:%{error:define pkgroot}}
%{!?source_date_epoch:%{error:define source_date_epoch}}

%global source_date_epoch_from_changelog 0
%global _buildhost reproducible
%define _binary_payload w6.xzdio
%define _build_id_links none
%global debug_package %{nil}
%global __strip /bin/true

Name:           kingres-witness
Version:        %{witness_version}
Release:        %{revision}%{?dist}
Summary:        A witness of the KingresDB multi-node ledger
License:        AGPL-3.0-only
URL:            https://github.com/KingresDB/Kingres
Vendor:         RooyeKhat Media Co
Packager:       Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
ExclusiveArch:  x86_64
BuildRequires:  systemd-rpm-macros
Requires(pre):  shadow-utils
%{?systemd_requires}

%description
kingres-witness follows the checkpoints of one or more KingresDB ledger logs and cosigns a new checkpoint only when it extends
the last one it cosigned, so that a history that was rewritten or shown differently to different people is refused.  It speaks
the C2SP tlog-witness protocol and signs with the Ed25519 checkpoint cosignature of C2SP tlog-cosignature.

A witness protects an auditor only when it is run by an organisation that is not the operator of the cluster it watches.  The
service is not enabled by the package: make the key and edit /etc/kingres-witness/witness.json first.  The key file and the
state must never be restored from a backup.

%prep

%build

%install
cp -a %{pkgroot}/. %{buildroot}/

%pre
getent group kingres-witness >/dev/null || groupadd -r kingres-witness
getent passwd kingres-witness >/dev/null || \
    useradd -r -g kingres-witness -d /nonexistent -s /sbin/nologin -c "KingresDB ledger witness" kingres-witness
exit 0

%post
install -d -o root -g kingres-witness -m 0750 /etc/kingres-witness
install -d -o kingres-witness -g kingres-witness -m 0700 /var/lib/kingres-witness
# Not enabled and not started: the key and the configuration come first.  An upgrade restarts a witness that was running.
%systemd_post_nopreset kingres-witness.service
if [ "$1" -ge 2 ] && systemctl --quiet is-active kingres-witness.service 2>/dev/null; then
    systemctl --system restart kingres-witness.service >/dev/null 2>&1 || :
fi
exit 0

%preun
%systemd_preun kingres-witness.service

%postun
%systemd_postun kingres-witness.service
# Not even an erase deletes the key file, the state or the user (see the description).

%files
%license %{_docdir}/kingres-witness/AGPL-3.0.txt
%doc %{_docdir}/kingres-witness/README.md
%doc %{_docdir}/kingres-witness/witness.example.json
%{_bindir}/kingres-witness
%{_unitdir}/kingres-witness.service
%{_mandir}/man8/kingres-witness.8*
%attr(0640,root,root) %config(noreplace) /etc/kingres-witness/witness.json

%changelog
* Wed Dec 02 2026 Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com> - %{witness_version}-%{revision}
- The witness of the multi-node ledger as a package of its own (phase 8).
