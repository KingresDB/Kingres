# contrib/kingres_ldap_password/Makefile
#
# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co

MODULE_big = kingres_ldap_password
OBJS = \
	$(WIN32RES) \
	src/kingres_ldap_password.o

PGFILEDESC = "kingres_ldap_password - the stored LDAP bind password for KingresDB (ldap_password_hook)"

TAP_TESTS = 1

# KLP_TEST_FUNCS adds the SQL-callable test functions of t/001_hook.pl; the
# product is built without it (meson never sets it).
PG_CPPFLAGS = -I$(srcdir)/src -Werror=implicit-function-declaration $(KLP_CPPFLAGS)
SHLIB_LINK += -lcrypto

ifdef USE_PGXS
PG_CONFIG = pg_config
PGXS := $(shell $(PG_CONFIG) --pgxs)
include $(PGXS)
else
subdir = contrib/kingres_ldap_password
top_builddir = ../..
include $(top_builddir)/src/Makefile.global
include $(top_srcdir)/contrib/contrib-global.mk
endif
