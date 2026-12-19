<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A small dependency-free SVG line chart for the metrics endpoint. Multiple series share axes.
// Lines differ by colour and by dash pattern, and the legend names every series.
import { computed, useId } from 'vue'
import SafeName from './SafeName.vue'
import { formatBytes, formatNumber } from '@/lib/format'
import { safeText } from '@/lib/safe-text'

const uid = useId()

export interface ChartSeries {
  label: string
  points: { t: number; v: number | null }[]
}

const props = withDefaults(
  defineProps<{
    title: string
    series: ChartSeries[]
    unit: 'percent' | 'bytes' | 'count' | 'countPerSecond' | 'seconds'
    height?: number
  }>(),
  { height: 140 },
)

const W = 400
const PAD = { l: 44, r: 8, t: 8, b: 18 }
const DASHES = ['', '5 3', '1 3', '8 3 1 3']

function fmt(v: number): string {
  switch (props.unit) {
    case 'percent':
      return `${v.toFixed(v < 10 ? 1 : 0)}%`
    case 'bytes':
      return formatBytes(v)
    case 'seconds':
      return `${v.toFixed(v < 10 ? 2 : 0)} s`
    case 'countPerSecond':
      return `${formatNumber(v, v < 10 ? 1 : 0)}/s`
    default:
      return formatNumber(v, v < 10 && !Number.isInteger(v) ? 1 : 0)
  }
}

const bounds = computed(() => {
  let tMin = Infinity
  let tMax = -Infinity
  let vMax = props.unit === 'percent' ? 100 : 0
  for (const s of props.series)
    for (const p of s.points) {
      tMin = Math.min(tMin, p.t)
      tMax = Math.max(tMax, p.t)
      if (p.v !== null && props.unit !== 'percent') vMax = Math.max(vMax, p.v)
    }
  if (!Number.isFinite(tMin)) return null
  return { tMin, tMax: tMax === tMin ? tMin + 1 : tMax, vMax: vMax === 0 ? 1 : vMax * 1.1 }
})

function x(t: number): number {
  const b = bounds.value
  if (!b) return PAD.l
  return PAD.l + ((t - b.tMin) / (b.tMax - b.tMin)) * (W - PAD.l - PAD.r)
}
function y(v: number): number {
  const b = bounds.value
  if (!b) return props.height - PAD.b
  return PAD.t + (1 - v / b.vMax) * (props.height - PAD.t - PAD.b)
}

const paths = computed(() =>
  props.series.map((s, i) => {
    let d = ''
    let pen = false
    for (const p of s.points) {
      if (p.v === null) {
        pen = false
        continue
      }
      d += `${pen ? 'L' : 'M'}${x(p.t).toFixed(1)} ${y(p.v).toFixed(1)}`
      pen = true
    }
    // A single line gets a soft area under it; with several lines the fills would hide each other.
    const live = s.points.filter((p) => p.v !== null)
    const first = live[0]
    const last = live[live.length - 1]
    const area =
      props.series.length === 1 && first && last && live.length === s.points.length
        ? `${d}L${x(last.t).toFixed(1)} ${y(0).toFixed(1)}L${x(first.t).toFixed(1)} ${y(0).toFixed(1)}Z`
        : ''
    return {
      label: s.label,
      d,
      area,
      dash: DASHES[i % DASHES.length] ?? '',
      cls: `s${(i % 6) + 1}`,
    }
  }),
)

const ticks = computed(() => {
  const b = bounds.value
  if (!b) return []
  return [0, 0.5, 1].map((f) => ({ v: b.vMax * f, y: y(b.vMax * f) }))
})

const timeLabels = computed(() => {
  const b = bounds.value
  if (!b) return null
  const f = (t: number) => new Date(t).toISOString().slice(11, 16)
  return { from: f(b.tMin), to: f(b.tMax) }
})

const latest = computed(() =>
  props.series.map((s) => {
    const last = [...s.points].reverse().find((p) => p.v !== null)
    return { label: s.label, value: last?.v ?? null }
  }),
)

const description = computed(() =>
  latest.value
    .map((l) => `${safeText(l.label, 60)}: ${l.value === null ? 'no data' : fmt(l.value)}`)
    .join('; '),
)
</script>

<template>
  <figure class="chart">
    <figcaption>{{ title }}</figcaption>
    <svg
      v-if="bounds"
      :viewBox="`0 0 ${W} ${height}`"
      role="img"
      :aria-label="`${title}. Latest: ${description}`"
      preserveAspectRatio="none"
    >
      <defs>
        <linearGradient
          :id="`${uid}-grad`"
          gradientUnits="userSpaceOnUse"
          x1="0"
          y1="0"
          x2="0"
          :y2="height"
        >
          <stop offset="0" stop-color="#fff" />
          <stop offset="1" stop-color="#000" />
        </linearGradient>
        <mask
          :id="`${uid}-fade`"
          maskUnits="userSpaceOnUse"
          x="0"
          y="0"
          :width="W"
          :height="height"
        >
          <rect x="0" y="0" :width="W" :height="height" :fill="`url(#${uid}-grad)`" />
        </mask>
      </defs>
      <g class="grid">
        <template v-for="t in ticks" :key="t.v">
          <line :x1="PAD.l" :x2="W - PAD.r" :y1="t.y" :y2="t.y" />
          <text :x="PAD.l - 4" :y="t.y + 3" text-anchor="end">{{ fmt(t.v) }}</text>
        </template>
      </g>
      <g v-if="timeLabels" class="grid">
        <text :x="PAD.l" :y="height - 4">{{ timeLabels.from }}</text>
        <text :x="W - PAD.r" :y="height - 4" text-anchor="end">{{ timeLabels.to }} UTC</text>
      </g>
      <template v-for="p in paths" :key="`area-${p.label}`">
        <path
          v-if="p.area"
          :d="p.area"
          :class="['area', p.cls]"
          stroke="none"
          :mask="`url(#${uid}-fade)`"
        />
      </template>
      <path
        v-for="p in paths"
        :key="p.label"
        :d="p.d"
        :class="p.cls"
        :stroke-dasharray="p.dash"
        fill="none"
        stroke-width="2"
        stroke-linejoin="round"
        stroke-linecap="round"
        vector-effect="non-scaling-stroke"
      />
    </svg>
    <p v-else class="muted">No data in this period.</p>
    <ul v-if="series.length > 1 || latest.length" class="legend">
      <li v-for="(l, i) in latest" :key="l.label">
        <svg class="swatch" width="22" height="8" aria-hidden="true">
          <line
            x1="0"
            x2="22"
            y1="4"
            y2="4"
            :class="`s${(i % 6) + 1}`"
            :stroke-dasharray="DASHES[i % DASHES.length]"
            stroke-width="2"
          />
        </svg>
        <span class="legend-label"><SafeName :value="l.label" kind="name" :max="60" /></span>
        <span class="legend-value num">{{ l.value === null ? '-' : fmt(l.value) }}</span>
      </li>
    </ul>
  </figure>
</template>

<style scoped>
.chart {
  margin: 0;
}
figcaption {
  font-weight: 600;
  font-size: var(--fs-md);
  margin-bottom: var(--s-2);
}
/* The soft fill takes the colour of its line (the line classes set the stroke; the fill follows). */
.area {
  fill: var(--g-1);
  opacity: 0.32;
}
.area.s2 {
  fill: var(--g-2);
}
.area.s3 {
  fill: var(--g-3);
}
.area.s4 {
  fill: var(--g-4);
}
.area.s5 {
  fill: var(--g-5);
}
.area.s6 {
  fill: var(--g-6);
}
/* Only the plot fills the width. The same rule on every svg stretched the legend's line samples
   over the whole row and left the names and values a few characters of width each. */
figure > svg {
  width: 100%;
  display: block;
}
.grid line {
  stroke: var(--c-border);
  stroke-width: 1;
  stroke-dasharray: 2 4;
  opacity: 0.8;
}
.grid text {
  fill: var(--c-text-muted);
  font-size: 9px;
  font-variant-numeric: tabular-nums;
}
.s1 {
  stroke: var(--g-1);
}
.s2 {
  stroke: var(--g-2);
}
.s3 {
  stroke: var(--g-3);
}
.s4 {
  stroke: var(--g-4);
}
.s5 {
  stroke: var(--g-5);
}
.s6 {
  stroke: var(--g-6);
}
/* One series per line: sample, name, latest value at the right edge. A long name is shortened
   with an ellipsis (SafeName keeps the whole name available) instead of breaking between letters. */
.legend {
  list-style: none;
  margin: var(--s-2) 0 0;
  padding: 0;
  display: grid;
  gap: 2px;
  font-size: var(--fs-sm);
}
.legend li {
  display: grid;
  grid-template-columns: 22px minmax(0, 1fr) auto;
  align-items: center;
  gap: var(--s-2);
}
.swatch {
  flex: none;
  width: 22px;
  height: 8px;
}
.legend-label {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.legend-value {
  color: var(--c-text-muted);
  white-space: nowrap;
}
</style>
