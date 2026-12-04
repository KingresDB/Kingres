// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

import type { components } from '@/api/schema'

type S = components['schemas']

/** The values a profile gives the four memory settings of an instance, in MiB (the ratios of the server, provisional). */
export function profileValues(
  mb: number,
  profile: string,
  custom?: S['MemoryCustomRatios'] | null,
) {
  const f = (x: number) => Math.floor(x)
  if (profile === 'cache')
    return { sb: f((mb * 2) / 5), ec: f((mb * 3) / 5), mw: Math.min(f(mb / 16), 2048) }
  if (profile === 'analytic')
    return {
      sb: f(mb / 4),
      ec: f((mb * 3) / 5),
      mw: Math.min(f(mb / 8), 4096),
      wm: Math.min(Math.max(f((mb - f(mb / 4)) / 4 / 100), 4), 256),
    }
  if (profile === 'custom' && custom)
    return {
      sb: f(mb * custom.sharedBuffers),
      ec: f(mb * custom.effectiveCacheSize),
      mw: Math.min(f(mb * custom.maintenanceWorkMem), custom.maintenanceWorkMemMaxMB),
    }
  return { sb: f(mb / 4), ec: f(mb / 2), mw: Math.min(f(mb / 16), 2048) }
}

const MIB = 1024 * 1024

/** The memory calculator for the one instance the setup creates, on a machine of physicalMb (the provisional defaults of the budget). */
export function setupFigures(q: S['MemoryQuota'], physicalMb: number): S['SetupMemoryFigures'] {
  const profile = q.profile ?? 'balanced'
  const figures = (quota: number) => {
    const v = profileValues(quota, profile, q.custom)
    const taken = v.sb * MIB
    const wm = (v as { wm?: number }).wm ?? 4
    const backends = (100 * (8 + 2 * wm) + 3 * v.mw) * MIB
    const reserve = Math.max(Math.floor(physicalMb / 10), 1024) * MIB
    const refused: S['SetupMemoryFigures']['refused'] = []
    if (profile !== 'balanced') {
      if (taken > Math.floor(physicalMb / 2) * MIB)
        refused.push({
          reason: 'memory_ceiling_exceeded',
          detail: 'The shared buffers would be above the memory ceiling.',
        })
      if (taken + backends + reserve > physicalMb * MIB)
        refused.push({
          reason: 'memory_overcommitted',
          detail:
            'The shared buffers, the connections and the reserve would be more than the memory.',
        })
    }
    return { taken, backends, reserve, refused }
  }
  const f = figures(q.totalMegabytes)
  let lo = 512
  let hi = Math.min(physicalMb, 16_777_216)
  if (!figuresRefused(figures(hi), profile)) lo = hi
  while (hi - lo > 1) {
    const mid = Math.floor((lo + hi) / 2)
    if (figuresRefused(figures(mid), profile)) hi = mid
    else lo = mid
  }
  return {
    physicalMegabytes: physicalMb,
    ceilingPercent: 50,
    takenBytes: f.taken,
    backendsBytes: f.backends,
    reserveBytes: f.reserve,
    leftBytes: physicalMb * MIB - f.taken - f.backends - f.reserve,
    largestQuotaMegabytes: lo,
    refused: f.refused,
  }
}

function figuresRefused(f: { refused: unknown[] }, profile: string): boolean {
  return profile !== 'balanced' && f.refused.length > 0
}
