// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The queries of the Warm-up page (contract 0.41.0, phase 20). Rule 1 of the design: the page calls `getWarmup` first and,
// while the feature is off, nothing else; every other query of the page is enabled by what `getWarmup` says, so a part that is off is never asked.
import { computed, type ComputedRef, type MaybeRefOrGetter, toValue } from 'vue'
import { useQuery, useQueryClient } from '@tanstack/vue-query'
import { endpoints } from '@/api/endpoints'
import { POLL, every } from '@/api/queries'

export const warmupKeys = {
  all: ['warmup'] as const,
  overview: ['warmup', 'overview'] as const,
  settings: ['warmup', 'settings'] as const,
  tables: ['warmup', 'tables'] as const,
  runs: ['warmup', 'runs'] as const,
  report: ['warmup', 'report'] as const,
  autoPrewarm: ['warmup', 'autoprewarm'] as const,
  databases: ['warmup', 'databases'] as const,
  hosts: ['warmup', 'hosts'] as const,
}

export type WarmupPart = 'manual' | 'autoPrewarm' | 'keeper' | 'advice' | 'profiles' | 'walMove'

export function useWarmupOverview() {
  return useQuery({
    queryKey: warmupKeys.overview,
    queryFn: endpoints.getWarmup,
    refetchInterval: every(POLL.normal),
  })
}

/** Whether a part works now, from the overview (the master switch and the switch of the part). */
export function useWarmupParts() {
  const overview = useWarmupOverview()
  const on = computed(() => overview.data.value?.enabled === true)
  const part = (p: WarmupPart) => computed(() => on.value && overview.data.value?.parts[p] === true)
  return { overview, on, part }
}

/** A query that is made only while `enabled` says its part is on. */
export function useWarmupQuery<T>(
  key: readonly unknown[] | ComputedRef<readonly unknown[]>,
  fn: () => Promise<T>,
  enabled: MaybeRefOrGetter<boolean>,
  poll: number = POLL.normal,
) {
  return useQuery({
    queryKey: key,
    queryFn: fn,
    enabled: () => toValue(enabled),
    refetchInterval: every(poll),
  })
}

export function useRefreshWarmup() {
  const qc = useQueryClient()
  return () => qc.invalidateQueries({ queryKey: warmupKeys.all })
}
