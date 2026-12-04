// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The command of the root script for the huge pages of a server (design section 16). It is built only from a whole number that the report carries, so
// that nothing a server sent can reach the command line an administrator copies.
import type { components } from '@/api/schema'

type Info = components['schemas']['HugePagesInfo']

/** Where the package installs the root script (the report says whether it is there). */
export const HUGE_PAGES_SCRIPT = '/usr/libexec/kingres/kingres-memory-host.sh'

/** The pages of the recommendation for vm.nr_hugepages, as an integer; null when there is none, it is not a plain whole number, or it is zero. */
export function reservePages(info: Info): number | null {
  const rec = info.recommendations?.find((r) => r.key === 'vm.nr_hugepages')
  if (!rec || !/^[0-9]{1,9}$/.test(rec.recommended)) return null
  const n = Number(rec.recommended)
  return n > 0 ? n : null
}

/** The command to copy, or null when the report holds no valid number of pages. */
export function reserveCommand(info: Info): string | null {
  const n = reservePages(info)
  return n === null ? null : `${HUGE_PAGES_SCRIPT} reserve --pages ${n}`
}
