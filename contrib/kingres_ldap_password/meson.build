# SPDX-License-Identifier: AGPL-3.0-only
# Portions Copyright (c) 2026, RooyeKhat Media Co

# The module opens sealed files with OpenSSL and the POSIX file calls; where the
# build has no OpenSSL, or on Windows, it is not built (nothing in the product
# needs it there: kingresd runs on Linux).
if not ssl.found() or host_system == 'windows'
  subdir_done()
endif

kingres_ldap_password_sources = files(
  'src/kingres_ldap_password.c',
)

kingres_ldap_password = shared_module('kingres_ldap_password',
  kingres_ldap_password_sources,
  include_directories: include_directories('src'),
  c_args: ['-Werror=implicit-function-declaration'],
  kwargs: contrib_mod_args + {
    'dependencies': [ssl, contrib_mod_args['dependencies']],
  },
)
contrib_targets += kingres_ldap_password

# The tests build the module again with the test functions (see t/): they are
# run through kingres/dev/ext.sh, which uses the Makefile.
