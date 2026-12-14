// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
import type { ChartSeries } from '@/components/LineChart.vue'
import type { MetricQueryResult } from '@/api/types'

/** Converts a metrics response to chart series, labelled per server or "Cluster". */
export function toChartSeries(result: MetricQueryResult | undefined): ChartSeries[] {
  if (!result) return []
  return result.series.map((s) => ({
    label:
      s.labels.serverId !== undefined
        ? `Server ${s.labels.serverId}`
        : (s.labels.databaseName ?? 'Cluster'),
    points: s.points.map((p) => ({ t: new Date(p.timestamp).getTime(), v: p.value })),
  }))
}

/** One line from a metrics answer: the mean of the series at each time stamp, oldest first (for a small chart). */
export function meanPoints(result: MetricQueryResult | undefined): number[] {
  if (!result) return []
  const sums = new Map<number, { sum: number; n: number }>()
  for (const s of result.series)
    for (const p of s.points) {
      if (p.value === null || p.value === undefined) continue
      const t = new Date(p.timestamp).getTime()
      const at = sums.get(t) ?? { sum: 0, n: 0 }
      at.sum += p.value
      at.n += 1
      sums.set(t, at)
    }
  return [...sums.entries()].sort((a, b) => a[0] - b[0]).map(([, v]) => v.sum / v.n)
}
