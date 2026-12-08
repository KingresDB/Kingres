# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/notary/packaging/rpm/kingres-notary.spec
#
# The RPM of kingres-notary for the RHEL family and Fedora, the counterpart of packaging/deb.  Like the Debian package it
# repackages a binary that scripts/build-one.sh made; nothing is compiled here.  build-rpm.sh calls rpmbuild with the macros:
#
#   notary_version   0.1.0 (a "-" of the source version is a "~" here)
#   revision          the package revision, 1 for the first build of a version
#   pkgroot           the assembled package root (build-rpm.sh makes it: the same files as the Debian package)
#   source_date_epoch the time of the commit built
#
# The service is NOT enabled or started by the package (the key and the configuration come first), and the key file and the
# state are never removed by an uninstall: losing either means a new notary.  The unit is the one of the Debian package.

%{!?notary_version:%{error:define notary_version}}
%{!?revision:%{error:define revision}}
%{!?pkgroot:%{error:define pkgroot}}
%{!?source_date_epoch:%{error:define source_date_epoch}}

%global source_date_epoch_from_changelog 0
%global _buildhost reproducible
%define _binary_payload w6.xzdio
%define _build_id_links none
%global debug_package %{nil}
%global __strip /bin/true

Name:           kingres-notary
Version:        %{notary_version}
Release:        %{revision}%{?dist}
Summary:        A validator of the KingresDB checkpoint notary
License:        AGPL-3.0-only AND Apache-2.0 AND BSD-3-Clause AND MIT AND ISC AND MPL-2.0
URL:            https://github.com/KingresDB/Kingres
Vendor:         RooyeKhat Media Co
Packager:       Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com>
ExclusiveArch:  x86_64
BuildRequires:  systemd-rpm-macros
Requires(pre):  shadow-utils
%{?systemd_requires}

%description
kingres-notary is one validator of a CometBFT network that records the signed checkpoints of KingresDB ledger logs in one order. It verifies each
checkpoint and its consistency proof, refuses a rollback or a fork and keeps two conflicting checkpoints of one size as evidence. It executes no SQL.

Validators run by one party are one trust domain with that party. The service is not enabled by the package: make the home directory with
kingres-notary init first. The validator signing state must never be restored from a backup.

%prep

%build

%install
cp -a %{pkgroot}/. %{buildroot}/

%pre
getent group kingres-notary >/dev/null || groupadd -r kingres-notary
getent passwd kingres-notary >/dev/null || \
    useradd -r -g kingres-notary -d /nonexistent -s /sbin/nologin -c "KingresDB ledger notary" kingres-notary
exit 0

%post
install -d -o kingres-notary -g kingres-notary -m 0700 /var/lib/kingres-notary
# Not enabled and not started: the key and the configuration come first.  An upgrade restarts a notary that was running.
%systemd_post_nopreset kingres-notary.service
if [ "$1" -ge 2 ] && systemctl --quiet is-active kingres-notary.service 2>/dev/null; then
    systemctl --system restart kingres-notary.service >/dev/null 2>&1 || :
fi
exit 0

%preun
%systemd_preun kingres-notary.service

%postun
%systemd_postun kingres-notary.service
# Not even an erase deletes the home directory or the user (see the description).

%files
%license %{_docdir}/kingres-notary/AGPL-3.0.txt
%doc %{_docdir}/kingres-notary/README.md
%doc %{_docdir}/kingres-notary/DEPENDENCIES.md
%license %{_docdir}/kingres-notary/licenses
%{_bindir}/kingres-notary
%{_unitdir}/kingres-notary.service
%{_mandir}/man8/kingres-notary.8*

%changelog
* Wed Dec 02 2026 Mohammad Rasoul Kazemi (RooyeKhat) <rooyekhat.media@gmail.com> - %{notary_version}-%{revision}
- The notary of the multi-node ledger as a package of its own (phase 8).
