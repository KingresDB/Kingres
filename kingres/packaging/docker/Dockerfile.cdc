# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# The image variant kingres:<version>-pgNN-cdc (phase 25, design section 13, decisions P25-4 and P25-15): the plain
# image plus the change data capture runner with its own Java runtime, and a small root launcher that starts each
# runner under its own user.  Built by kingres/packaging/cdc/build-cdc-image.sh, which stages /cdc-root from the
# package build.  The plain and full images are not touched: this file only adds a layer on top of one of them.
ARG BASE
FROM ${BASE}
USER root
COPY cdc-root/opt/kingres-cdc /opt/kingres-cdc
COPY cdc-root/usr/share/doc/kingres-cdc /usr/share/doc/kingres-cdc
COPY cdc-root/etc/kingres/cdc-runner.conf /etc/kingres/cdc-runner.conf
COPY kingres-cdc-launcher /opt/kingres-cdc/bin/kingres-cdc-launcher
COPY cdc-entrypoint /usr/local/bin/kingres-cdc-entrypoint
RUN command -v setpriv >/dev/null && command -v prlimit >/dev/null \
&& groupadd --system kingres-cdc && useradd --system --gid kingres-cdc --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin kingres-cdc \
 && install -d -m 0700 -o kingres-cdc -g kingres-cdc /var/lib/kingres-cdc /var/lib/kingres-cdc/state \
 && chmod 0755 /opt/kingres-cdc/bin/kingres-cdc-launcher /usr/local/bin/kingres-cdc-entrypoint \
 && chown -R root:root /opt/kingres-cdc && chmod 0644 /etc/kingres/cdc-runner.conf \
 && test -x /opt/kingres-cdc/jre/bin/java && test -x /opt/kingres-cdc/bin/kingres-cdc-runner \
 && test "$(stat -c %a /var/lib/kingres)" = 750
LABEL org.kingres.cdc="1"
# The runner's state is a volume owned by kingres-cdc (a recreated container keeps the cache).
VOLUME ["/var/lib/kingres", "/var/lib/kingres-cdc/state"]
# The entrypoint starts as root (decision P25-15) and drops to the user kingres for the rest.
USER root
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/kingres-cdc-entrypoint"]
CMD []
