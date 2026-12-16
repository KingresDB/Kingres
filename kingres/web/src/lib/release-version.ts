// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

/** The three numbers of a release version: `0.56.0`, and `0.56.0-1` (a packaging revision after a dash or a plus is not part of the release). null when it is not that. */
export function releaseNumbers(v: string): [number, number, number] | null {
  const m = /^v?(\d+)\.(\d+)\.(\d+)(?:[-+~][0-9A-Za-z.+~-]*)?$/.exec(v.trim())
  return m ? [Number(m[1]), Number(m[2]), Number(m[3])] : null
}

/** -1, 0 or 1 by the three numbers; null when either is not a release version. */
export function compareRelease(a: string, b: string): number | null {
  const x = releaseNumbers(a)
  const y = releaseNumbers(b)
  if (!x || !y) return null
  for (let i = 0; i < 3; i++) if (x[i]! !== y[i]!) return x[i]! < y[i]! ? -1 : 1
  return 0
}

/**
 * Is `release` newer than what at least one of the servers runs? A cluster with no server in the answer, or a version that cannot be read, keeps the release listed: the page
 * hides a release only when it is sure that no server runs anything older.
 */
export function isNewerForSomeServer(release: string, serverVersions: string[]): boolean {
  if (serverVersions.length === 0) return true
  return serverVersions.some((s) => {
    const c = compareRelease(s, release)
    return c === null || c < 0
  })
}
