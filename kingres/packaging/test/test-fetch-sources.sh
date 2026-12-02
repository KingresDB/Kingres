#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (c) 2026, RooyeKhat Media Co
#
# kingres/packaging/test/test-fetch-sources.sh
#
# Tests, without Docker and without the network, the way the source archives of the bundled extensions get into a build:
#   - extensions/fetch-sources.sh with a stand-in for curl: the parser (quoted digests, several entries and majors), a good
#     download, the cache hit, a wrong digest (no retry, nothing kept), HTTP 404 (no retry) and a network error (retried), a
#     cache file with the wrong content, a symlink in the cache, --offline with an empty cache, --stage-to (non-empty folder,
#     re-hashed copy), a cache directory that is open to others or on a temporary file system, the stale download folders;
#   - the apt steps of docker/Dockerfile (static: retries on, no --fix-missing, the retry function works);
#   - build/stage-ext-cache.sh (the copy for the unprivileged build user of a build as root);
#   - extensions/build-extension.sh: KINGRES_EXT_NO_DOWNLOAD=1 refuses to download, a cached archive is used;
#   - extensions/build-all.sh: --jobs reaches every extension build, no --jobs without it, bad values are refused; build.sh gives its job count to build-all.sh;
#   - rpm/build-rpm.sh and docker/build-image.sh with a stand-in for docker: a target without a pin file is refused, the
#     build arguments (BUILDER_PINS, EXT_SOURCES), the archives are in the build context while docker runs and gone afterwards.
#
# Usage: test-fetch-sources.sh [--work DIR]      (default $HOME/kingres-test-fetch; the folder is removed at the end)

set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(cd "${here}/.." && pwd)"
fetch="${pkg}/extensions/fetch-sources.sh"
work="${HOME}/kingres-test-fetch"
while [ "$#" -gt 0 ]; do case "$1" in --work) work="$2"; shift 2 ;; *) echo "unknown argument $1" >&2; exit 2 ;; esac; done
# shellcheck source=lib.sh
. "${here}/lib.sh"

[ ! -e "${work}" ] || { echo "test-fetch-sources.sh: ${work} exists; remove it or give --work" >&2; exit 2; }
mkdir -p "${work}/bin"
trap 'rm -rf "${work}"' EXIT

# ---- stand-ins -----------------------------------------------------------------
cat >"${work}/bin/curl" <<'STUB'
#!/usr/bin/env bash
# STUB_CURL_MODE: good (the fixture), bad (other bytes), 404, net (exit 6)
echo "curl $*" >>"${STUB_CURL_LOG}"
out=""; wo=""; url=""
while [ "$#" -gt 0 ]; do
    case "$1" in --output) out="$2"; shift 2 ;; --write-out) wo="$2"; shift 2 ;; --proto|--max-redirs|--connect-timeout|--max-time|--max-filesize) shift 2 ;; --*) shift ;; *) url="$1"; shift ;; esac
done
case "${STUB_CURL_MODE:-good}" in
    good) f="${STUB_FIXTURE}"; case "${url}" in *projtwo*) f="${STUB_FIXTURE2}" ;; esac; cp "${f}" "${out}"; [ -z "${wo}" ] || printf 200; exit 0 ;;
    bad)  printf 'not what the pin says' >"${out}"; [ -z "${wo}" ] || printf 200; exit 0 ;;
    404)  [ -z "${wo}" ] || printf 404; echo "curl: (22) The requested URL returned error: 404" >&2; exit 22 ;;
    408|429|503) [ -z "${wo}" ] || printf "%s" "${STUB_CURL_MODE}"; echo "curl: (22) The requested URL returned error: ${STUB_CURL_MODE}" >&2; exit 22 ;;
    big)  truncate -s 209715201 "${out}"; [ -z "${wo}" ] || printf 200; exit 0 ;;
    net)  [ -z "${wo}" ] || printf 000; echo "curl: (6) Could not resolve host" >&2; exit 6 ;;
esac
STUB
cat >"${work}/bin/docker" <<'STUB'
#!/usr/bin/env bash
echo "docker $*" >>"${STUB_DOCKER_LOG}"
ctx="${*: -1}"
echo "context: $(ls -A "${ctx}/.kingres-ext-cache" 2>/dev/null | tr '\n' ' ')" >>"${STUB_DOCKER_LOG}"
exit 0
STUB
chmod +x "${work}/bin/curl" "${work}/bin/docker"
export PATH="${work}/bin:${PATH}"
export STUB_CURL_LOG="${work}/curl.log" STUB_DOCKER_LOG="${work}/docker.log" KINGRES_EXT_FETCH_PAUSE=0
: >"${STUB_CURL_LOG}"; : >"${STUB_DOCKER_LOG}"

printf 'fixture archive of project one\n' >"${work}/fixture1"
printf 'fixture archive of project two\n' >"${work}/fixture2"
sha1="$(sha256sum "${work}/fixture1" | cut -d' ' -f1)"
sha2="$(sha256sum "${work}/fixture2" | cut -d' ' -f1)"
export STUB_FIXTURE="${work}/fixture1" STUB_FIXTURE2="${work}/fixture2"
mkdir -p "${work}/ext/projone" "${work}/ext/projtwo"
cat >"${work}/ext/projone/source.yaml" <<EOF
name: projone
sources:
  - majors: [18, 19]
    version: 1.0
    url: https://github.com/example/projone/archive/refs/tags/v1.0.tar.gz   # a comment
    sha256: ${sha1}
    commit: 0000000000000000000000000000000000000000
EOF
cat >"${work}/ext/projtwo/source.yaml" <<EOF
name: projtwo
sources:
  - majors: [18]
    url: "https://github.com/example/projtwo/archive/refs/tags/18.tar.gz"
    sha256: '${sha2}'
  - majors: [19]
    url: https://github.com/example/projtwo/archive/refs/tags/19.tar.gz
    sha256: ${sha2}
EOF
calls() { grep -c '^curl' "${STUB_CURL_LOG}" || true; }
reset() { : >"${STUB_CURL_LOG}"; }
newcache() { c="${work}/cache$1"; mkdir -p "${c}"; chmod 0700 "${c}"; }
run() { set +e; out="$("$@" 2>&1)"; rc=$?; set -e; }
has() { printf '%s\n' "${out}" | grep -q -- "$1"; }

note "the parser and a good download"
newcache 1; reset
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext" --cache "${c}" --major 18
check_eq "exit 0" 0 "${rc}"
check "both digests (plain, double and single quoted, comment after the url) are in the cache" test -f "${c}/${sha1}.tar.gz" -a -f "${c}/${sha2}.tar.gz"
check_eq "projone and projtwo (major 18) are two downloads" 2 "$(calls)"
check "the last line of the output is the cache directory" test "$(printf '%s\n' "${out}" | tail -1)" = "${c}"
check "downloads use https only, tls 1.2 and --fail" grep -q -- "--proto =https --tlsv1.2 --fail" "${STUB_CURL_LOG}"
reset
run env STUB_CURL_MODE=bad bash "${fetch}" --ext-root "${work}/ext" --cache "${c}" --major 19
check_eq "a second run with a complete cache needs no download (even where curl would give bad bytes)" 0 "$(calls)"
check_eq "and exits 0" 0 "${rc}"
run env STUB_CURL_MODE=bad bash "${fetch}" --ext-root "${work}/ext" --cache "${c}" --offline
check_eq "--offline with a complete cache exits 0" 0 "${rc}"

note "a wrong digest, HTTP errors, network errors"
newcache 2; reset
run env STUB_CURL_MODE=bad bash "${fetch}" --ext-root "${work}/ext" --cache "${c}" --retries 3
check "a wrong digest stops the run" test "${rc}" -ne 0
check_eq "it is tried once, not retried" 1 "$(calls)"
check "the message says it is not a network error" has 'not a network error'
check "nothing is kept under the digest name" test ! -e "${c}/${sha1}.tar.gz"
check "and no download folder is left" test -z "$(find "${c}" -maxdepth 1 -name '.dl.*')"
newcache 3; reset
run env STUB_CURL_MODE=404 bash "${fetch}" --ext-root "${work}/ext" --cache "${c}" --retries 4
check "HTTP 404 stops the run" test "${rc}" -ne 0
check_eq "and is not retried" 1 "$(calls)"
check "the message says which file to put where" has "as ${sha1}.tar.gz"
newcache 4; reset
run env STUB_CURL_MODE=net bash "${fetch}" --ext-root "${work}/ext" --cache "${c}" --retries 3
check "a network error stops the run after the retries" test "${rc}" -ne 0
check_eq "and is retried (3 attempts)" 3 "$(calls)"

note "the cache is not trusted by name"
newcache 5; reset
printf 'junk' >"${c}/${sha1}.tar.gz"
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext" --cache "${c}" --major 19
check_eq "a cache file with the wrong content is replaced" "${sha1}" "$(sha256sum "${c}/${sha1}.tar.gz" | cut -d' ' -f1)"
check "and the run said so" has 'removing it'
newcache 6; reset
ln -s "${work}/fixture1" "${c}/${sha1}.tar.gz"
mkdir -p "${work}/ext1only"; cp -r "${work}/ext/projone" "${work}/ext1only/"
run env STUB_CURL_MODE=bad bash "${fetch}" --ext-root "${work}/ext1only" --cache "${c}" --stage-to "${work}/stage6"
check_eq "a symlink in the cache to the right bytes is accepted" 0 "${rc}"
check "the staged copy is a regular file" test -f "${work}/stage6/${sha1}.tar.gz" -a ! -L "${work}/stage6/${sha1}.tar.gz"
check_eq "and has the digest" "${sha1}" "$(sha256sum "${work}/stage6/${sha1}.tar.gz" | cut -d' ' -f1)"
newcache 7; reset
printf 'other bytes' >"${work}/other"; ln -s "${work}/other" "${c}/${sha1}.tar.gz"
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache "${c}"
check "a symlink to wrong bytes is replaced by the download, not followed" test -f "${c}/${sha1}.tar.gz" -a ! -L "${c}/${sha1}.tar.gz"
check_eq "and the file the link pointed to is untouched" "other bytes" "$(cat "${work}/other")"

note "offline, stage-to, the directory of the cache"
newcache 8; reset
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache "${c}" --offline
check "--offline with an empty cache stops" test "${rc}" -ne 0
check_eq "without a single download" 0 "$(calls)"
check "the message says which file goes where" has "${sha1}.tar.gz"
mkdir -p "${work}/stage9"; echo x >"${work}/stage9/x"
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache "${c}" --stage-to "${work}/stage9"
check "--stage-to a folder that is not empty is refused" test "${rc}" -ne 0
mkdir -p "${work}/cache10"; chmod 0777 "${work}/cache10"
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache "${work}/cache10"
check "a cache directory that others can write to is refused" test "${rc}" -ne 0
check "and the message says why" has 'can write'
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache /var/tmp/kingres-test-cache
check "a cache on a temporary file system is refused" test "${rc}" -ne 0
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache relative/dir
check "a relative cache path is refused" test "${rc}" -ne 0
newcache 11
mkdir -p "${c}/.dl.oldold" "${c}/.dl.newnew"; touch -d '3 hours ago' "${c}/.dl.oldold"
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache "${c}"
check "a download folder older than two hours is removed" test ! -e "${c}/.dl.oldold"
check "a recent one (maybe another run's) is kept" test -d "${c}/.dl.newnew"
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext" --cache "${work}/cache12" --major 18
check "a cache directory that does not exist is made, closed to others" test "$(stat -c %a "${work}/cache12")" = 700
mkdir -p "${work}/noext"
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/noext" --cache "${c}"
check_eq "a folder without source.yaml is not an error" 0 "${rc}"
cat >"${work}/ext1only/projone/source.yaml" <<EOF
sources:
  - majors: [18]
    url: https://example.com/x.tar.gz
    sha256: ${sha1}
EOF
run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1only" --cache "${c}"
check "a host that the recipe format does not allow is refused" test "${rc}" -ne 0

note "the real source.yaml files of the repository"
newcache 13; reset
# fetch-sources.sh walks the projects in the order of the glob */source.yaml, so the first download that fails is the one of the first project in that order
for first_yaml in "${pkg}/../extensions"/*/source.yaml; do break; done
first_sha="$(sed -n 's/^[[:space:]]*sha256:[[:space:]]*//p' "${first_yaml}" | head -1 | tr -d "\"'")"
run env STUB_CURL_MODE=bad bash "${fetch}" --ext-root "${pkg}/../extensions" --cache "${c}"
check "the digest in the message is the first one of the first real source.yaml" has "${first_sha}"
check_eq "nothing is stored for a wrong download" 0 "$(find "${c}" -maxdepth 1 -name '*.tar.gz' | wc -l)"

note "which HTTP answers are retried"
mkdir -p "${work}/ext1b"; cp -r "${work}/ext/projone" "${work}/ext1b/"
for st in 408 429 503; do
    newcache "r${st}"; reset
    run env STUB_CURL_MODE="${st}" bash "${fetch}" --ext-root "${work}/ext1b" --cache "${c}" --retries 3
    check_eq "HTTP ${st} is retried (3 attempts)" 3 "$(calls)"
    check "and the run fails after them" test "${rc}" -ne 0
done
newcache big; reset
run env STUB_CURL_MODE=big bash "${fetch}" --ext-root "${work}/ext1b" --cache "${c}" --retries 3
check "a file over 200 MiB is refused even though the server named no length" test "${rc}" -ne 0
check "the message says why" has '200 MiB'
check_eq "it is not retried" 1 "$(calls)"
check "nothing is kept" test -z "$(find "${c}" -maxdepth 1 -name '*.tar.gz')"
if [ "$(id -u)" -ne 0 ]; then
    run env STUB_CURL_MODE=good bash "${fetch}" --ext-root "${work}/ext1b" --cache /usr/share
    check "a cache directory owned by another uid (root's /usr/share) is refused" test "${rc}" -ne 0
    check "and the message says how to fix it" has 'owned by uid 0'
else
    echo "SKIP  a cache owned by another uid: this run is root (the check needs a second user)"
fi

# ---- the apt steps of the image Dockerfile ----------------------------------------------------
note "docker/Dockerfile: every apt-get update and install retries, and none skips a missing package"
df="${pkg}/docker/Dockerfile"
apt_total="$(grep -o 'apt-get [^&]*\(update\|install -y\)' "${df}" | wc -l)"
apt_retry="$(grep -o 'retry apt-get -o Acquire::Retries=5 \(update\|install -y\)' "${df}" | wc -l)"
check "the Dockerfile has apt steps" test "${apt_total}" -ge 4
check_eq "every apt-get update and install is wrapped in retry with Acquire::Retries=5" "${apt_total}" "${apt_retry}"
check "the apt configuration of the snapshot sets Acquire::Retries" grep -q 'Acquire::Retries "5"' "${df}"
check "no step uses --fix-missing (a missing package must fail the build)" test -z "$(grep -e '--fix-missing' "${df}" | grep -v '^[[:space:]]*#' || true)"
check "the retry function is defined in every RUN that uses it" test "$(grep -c '^RUN retry()' "${df}")" = 3
# the function itself, in the shell of the image (dash where there is one): two failures then success passes, three failures fail
retry_def="$(grep -m1 '^RUN retry()' "${df}" | tr -d '\r' | sed -e 's/^RUN //' -e 's/ [\]$//')"
cat >"${work}/retry-test.sh" <<EOT
${retry_def}
sleep() { :; }
cnt=0; flaky() { cnt=\$((cnt + 1)); [ "\${cnt}" -ge "\$1" ]; }
retry flaky 3 && echo pass3
cnt=0; retry flaky 4 || echo fail4
EOT
shell="sh"; if command -v dash >/dev/null; then shell="dash"; fi
check "retry succeeds when the third try works" test "$("${shell}" "${work}/retry-test.sh" 2>/dev/null | grep -c '^pass3$')" = 1
check "and gives up after three tries" test "$("${shell}" "${work}/retry-test.sh" 2>/dev/null | grep -c '^fail4$')" = 1

# ---- stage-ext-cache.sh ---------------------------------------------------------------------
note "the copy of the cache for the build user (a build as root)"
newcache 14
cp "${work}/fixture1" "${c}/${sha1}.tar.gz"; printf 'x' >"${c}/notes.txt"
run bash "${pkg}/build/stage-ext-cache.sh" "$(id -un)" "${c}" "${work}/for-user"
check_eq "the copy succeeds" 0 "${rc}"
check "the file is there, mode 0400" test "$(stat -c %a "${work}/for-user/${sha1}.tar.gz")" = 400
check "the folder is 0700 when downloads are allowed" test "$(stat -c %a "${work}/for-user")" = 700
check "a file whose name is not a digest is not copied" test ! -e "${work}/for-user/notes.txt"
run env KINGRES_EXT_NO_DOWNLOAD=1 bash "${pkg}/build/stage-ext-cache.sh" "$(id -un)" "${c}" "${work}/for-user2"
check "the folder is 0500 when nothing may be downloaded" test "$(stat -c %a "${work}/for-user2")" = 500
chmod 0700 "${work}/for-user2"
printf 'tampered' >"${c}/${sha2}.tar.gz"
run bash "${pkg}/build/stage-ext-cache.sh" "$(id -un)" "${c}" "${work}/for-user3"
check "a cache file that does not have its digest is refused" test "${rc}" -ne 0

# ---- build-extension.sh: NO_DOWNLOAD ---------------------------------------------------------
note "build-extension.sh: no download when KINGRES_EXT_NO_DOWNLOAD=1"
bx="${work}/bx"; mkdir -p "${bx}/kingres/packaging/extensions" "${bx}/pg/bin" "${bx}/pg/lib" "${bx}/pg/share" "${bx}/recipes/projone"
cp "${pkg}/extensions/build-extension.sh" "${bx}/kingres/packaging/extensions/"
cat >"${bx}/kingres/packaging/extensions/abi-digest.sh" <<'STUB'
#!/usr/bin/env bash
echo "combined 0123"
STUB
cat >"${bx}/pg/bin/pg_config" <<STUB
#!/usr/bin/env bash
case "\$1" in --version) echo "PostgreSQL 18.7" ;; --bindir) echo "${bx}/pg/bin" ;; --pkglibdir) echo "${bx}/pg/lib" ;; --sharedir) echo "${bx}/pg/share" ;; --pgxs) echo "${bx}/pg/pgxs.mk" ;; esac
STUB
: >"${bx}/pg/pgxs.mk"
cat >"${bx}/extbuild" <<STUB
#!/usr/bin/env bash
case "\$1" in
    vars) echo "X_NAME=projone X_SHA256=${sha1} X_URL=https://github.com/example/projone/archive/refs/tags/v1.0.tar.gz X_COMMIT=0 X_SIGNATURE=none" ;;
    checksrc) echo "stand-in: the archive is not checked here" >&2; exit 1 ;;
esac
STUB
chmod +x "${bx}"/kingres/packaging/extensions/*.sh "${bx}/pg/bin/pg_config" "${bx}/extbuild"
newcache 15; reset
run env KINGRES_BUILD_AS_ROOT=1 KINGRES_EXT_NO_DOWNLOAD=1 bash "${bx}/kingres/packaging/extensions/build-extension.sh" projone --major 18 --pg "${bx}/pg" --work "${bx}/w" --ext-root "${bx}/recipes" --extbuild "${bx}/extbuild" --no-tests --cache "${c}"
check "an archive that is not in the cache stops the build" test "${rc}" -ne 0
check "with the message about fetch-sources.sh" has 'fetch-sources.sh'
check_eq "and no download was tried" 0 "$(calls)"
run env KINGRES_BUILD_AS_ROOT=1 KINGRES_EXT_NO_DOWNLOAD=1 bash "${bx}/kingres/packaging/extensions/build-extension.sh" projone --major 18 --pg "${bx}/pg" --work "${bx}/w" --ext-root "${bx}/recipes" --extbuild "${bx}/extbuild" --no-tests
check "no cache at all under NO_DOWNLOAD stops the build too" has 'KINGRES_EXT_NO_DOWNLOAD=1'
cp "${work}/fixture1" "${c}/${sha1}.tar.gz"
run env KINGRES_BUILD_AS_ROOT=1 KINGRES_EXT_NO_DOWNLOAD=1 bash "${bx}/kingres/packaging/extensions/build-extension.sh" projone --major 18 --pg "${bx}/pg" --work "${bx}/w" --ext-root "${bx}/recipes" --extbuild "${bx}/extbuild" --no-tests --cache "${c}"
check "a cached archive is used" has 'using the cached archive'
check "and is checked again by extbuild (the stand-in refuses it)" has 'does not match the recipe'
check_eq "still no download" 0 "$(calls)"
rm -rf "${bx}/w"
run env KINGRES_BUILD_AS_ROOT=1 bash "${bx}/kingres/packaging/extensions/build-extension.sh" projone --major 18 --pg "${bx}/pg" --work "${bx}/w" --ext-root "${bx}/recipes" --extbuild "${bx}/extbuild" --no-tests
check "without NO_DOWNLOAD and without a cache the old behaviour downloads" has 'downloading'

# ---- build-all.sh and build.sh: the job count reaches the build of every bundled extension -----------------------------
note "build-all.sh: --jobs reaches build-extension.sh of every extension; no --jobs without it"
ba="${work}/ba"
mkdir -p "${ba}/kingres/packaging/extensions" "${ba}/recipes/projone" "${ba}/recipes/projtwo" "${ba}/pg" "${ba}/bin"
cp "${pkg}/extensions/build-all.sh" "${ba}/kingres/packaging/extensions/"
cat >"${ba}/kingres/packaging/extensions/build-extension.sh" <<'STUB'
#!/usr/bin/env bash
echo "build-extension $*" >>"${STUB_BE_LOG}"
STUB
printf '#!/usr/bin/env bash\nexit 0\n' >"${ba}/bin/extregistry-gen"
cp "${ba}/bin/extregistry-gen" "${ba}/bin/extbuild"
chmod +x "${ba}"/kingres/packaging/extensions/*.sh "${ba}"/bin/*
touch "${ba}/recipes/projone/source.yaml" "${ba}/recipes/projtwo/source.yaml"
export STUB_BE_LOG="${work}/be.log"
build_all() { run bash "${ba}/kingres/packaging/extensions/build-all.sh" --pg "${ba}/pg" --major 18 --work "${ba}/w" --ext-root "${ba}/recipes" --extbuild "${ba}/bin/extbuild" --no-tests "$@"; }
: >"${STUB_BE_LOG}"
build_all --jobs 3
check "build-all.sh with --jobs 3 succeeds" test "${rc}" -eq 0
check_eq "and both extensions were built with --jobs 3" 2 "$(grep -c -- '--jobs 3\b' "${STUB_BE_LOG}" || true)"
: >"${STUB_BE_LOG}"
build_all
check "build-all.sh without --jobs succeeds" test "${rc}" -eq 0
check_eq "and passes no --jobs on (build-extension.sh then uses every CPU)" 0 "$(grep -c -- '--jobs' "${STUB_BE_LOG}" || true)"
build_all --jobs 0
check "--jobs 0 is refused" test "${rc}" -ne 0
build_all --jobs 'x;y'
check "--jobs with something that is not a number is refused" test "${rc}" -ne 0
check_eq "build.sh gives its job count to both ways of calling build-all.sh (as root through the build user, and as the user itself)" 2 "$(grep -c -- '--jobs "${jobs}"' "${pkg}/build/build.sh" | tr -d ' ')"
check "build-extension.sh uses the count it is given and prints it" grep -q 'building with ${jobs} jobs' "${pkg}/extensions/build-extension.sh"

# ---- build-rpm.sh and build-image.sh ----------------------------------------------------------
note "build-rpm.sh and build-image.sh with a stand-in for docker"
repo="${work}/repo"; mkdir -p "${repo}"
git -C "${repo}" init -q; echo a >"${repo}/a"; git -C "${repo}" add a
git -C "${repo}" -c user.name=t -c user.email=t@example.com commit -q -m t
commit="$(git -C "${repo}" rev-parse HEAD)"
mkctx() { # mkctx NAME: a context with the docker and rpm packaging, the real meson.build and a dummy extension
    local x="${work}/ctx$1"; rm -rf "${x}"
    mkdir -p "${x}/kingres/packaging/rpm" "${x}/kingres/packaging/docker" "${x}/kingres/extensions"
    cp "${pkg}/rpm/Dockerfile" "${pkg}/rpm/targets.txt" "${x}/kingres/packaging/rpm/"
    cp "${pkg}/docker/Dockerfile" "${x}/kingres/packaging/docker/"
    cp -r "${work}/ext/projone" "${x}/kingres/extensions/projone"
    cp "${pkg}/../../meson.build" "${x}/meson.build"
    echo "${commit}" >"${x}/.kingres-commit"
    ctx="${x}"
}
export KINGRES_REPO="${repo}"
mkctx 1; newcache 16; : >"${STUB_DOCKER_LOG}"; reset
run env KINGRES_EXT_CACHE="${c}" bash "${pkg}/rpm/build-rpm.sh" --context "${ctx}" --target el9 --out "${work}/out1"
check "a target without a pin file is refused" test "${rc}" -ne 0
check "with the way to make one" has 'pin-builder.sh --target el9'
check_eq "before docker started" 0 "$(wc -c <"${STUB_DOCKER_LOG}")"
check_eq "and before anything was fetched" 0 "$(calls)"
mkdir -p "${ctx}/kingres/packaging/rpm/pins"; printf '# only a comment\n' >"${ctx}/kingres/packaging/rpm/pins/el9.txt"
run env KINGRES_EXT_CACHE="${c}" bash "${pkg}/rpm/build-rpm.sh" --context "${ctx}" --target el9 --out "${work}/out1"
check "a pin file with only comments is refused too" test "${rc}" -ne 0
printf 'gcc-0:11-1.el9.x86_64\n' >"${ctx}/kingres/packaging/rpm/pins/el9.txt"
run env KINGRES_EXT_FETCH=0 KINGRES_EXT_CACHE="${c}" bash "${pkg}/rpm/build-rpm.sh" --context "${ctx}" --target el9 --out "${work}/out1"
check "with a pin file the builder is pinned" grep -q 'BUILDER_PINS=enforce' "${STUB_DOCKER_LOG}"
check "KINGRES_EXT_FETCH=0 leaves the sources to the docker build" grep -q 'EXT_SOURCES=download' "${STUB_DOCKER_LOG}"
: >"${STUB_DOCKER_LOG}"
run env STUB_CURL_MODE=good KINGRES_EXT_CACHE="${c}" bash "${pkg}/rpm/build-rpm.sh" --context "${ctx}" --target el9 --out "${work}/out2"
check "by default the sources come from the cache" grep -q 'EXT_SOURCES=cache' "${STUB_DOCKER_LOG}"
check "the archive is in the build context while docker runs" grep -q "context: ${sha1}.tar.gz" "${STUB_DOCKER_LOG}"
check "and the context has no archives afterwards" test ! -e "${ctx}/.kingres-ext-cache"
mkctx 2; : >"${STUB_DOCKER_LOG}"
run env KINGRES_RPM_UNPINNED_BUILDER=1 KINGRES_EXT_FETCH=0 bash "${pkg}/rpm/build-rpm.sh" --context "${ctx}" --target el9 --out "${work}/out3"
check "KINGRES_RPM_UNPINNED_BUILDER=1 builds with BUILDER_PINS=off" grep -q 'BUILDER_PINS=off' "${STUB_DOCKER_LOG}"
mkctx 3; : >"${STUB_DOCKER_LOG}"
run env STUB_CURL_MODE=good KINGRES_EXT_CACHE="${c}" bash "${pkg}/docker/build-image.sh" --context "${ctx}" --tag kingres:test-fetch
check "the image build gets the sources from the context too" grep -q 'EXT_SOURCES=cache' "${STUB_DOCKER_LOG}"
check "with the archive in the context while docker runs" grep -q "context: ${sha1}.tar.gz" "${STUB_DOCKER_LOG}"
check "and none afterwards" test ! -e "${ctx}/.kingres-ext-cache"
: >"${STUB_DOCKER_LOG}"
run env STUB_CURL_MODE=net KINGRES_EXT_CACHE="${work}/cache17" bash "${pkg}/docker/build-image.sh" --context "${ctx}" --tag kingres:test-fetch
mkdir -p "${work}/cache17"; chmod 0700 "${work}/cache17"
run env STUB_CURL_MODE=net KINGRES_EXT_CACHE="${work}/cache17" bash "${pkg}/docker/build-image.sh" --context "${ctx}" --tag kingres:test-fetch
check "an image build whose archives cannot be fetched stops before docker" test "${rc}" -ne 0 -a ! -s "${STUB_DOCKER_LOG}"

summary
