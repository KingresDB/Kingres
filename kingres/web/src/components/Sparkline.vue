<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// A line without axes, for the summary cards: the shape of the last hour next to the number that is
// written beside it. It is decorative (the number and the chart below carry the meaning), so it is
// hidden from assistive technology. With fewer than two points nothing is drawn.
import { computed } from 'vue'

const props = withDefaults(defineProps<{ points: number[]; width?: number; height?: number }>(), {
  width: 120,
  height: 36,
})

const PAD = 2
const shape = computed(() => {
  const p = props.points
  if (p.length < 2) return null
  const lo = Math.min(...p)
  const hi = Math.max(...p)
  const span = hi - lo || 1
  const x = (i: number) => PAD + (i / (p.length - 1)) * (props.width - 2 * PAD)
  const y = (v: number) =>
    hi === lo ? props.height / 2 : PAD + (1 - (v - lo) / span) * (props.height - 2 * PAD)
  const line = p
    .map((v, i) => `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)} ${y(v).toFixed(1)}`)
    .join('')
  const area = `${line}L${x(p.length - 1).toFixed(1)} ${props.height}L${x(0).toFixed(1)} ${props.height}Z`
  return { line, area }
})
</script>

<template>
  <svg
    v-if="shape"
    class="spark"
    :viewBox="`0 0 ${width} ${height}`"
    preserveAspectRatio="none"
    aria-hidden="true"
    focusable="false"
  >
    <path class="spark-area" :d="shape.area" />
    <path class="spark-line" :d="shape.line" vector-effect="non-scaling-stroke" />
  </svg>
</template>

<style scoped>
.spark {
  display: block;
  width: 100%;
  height: 36px;
  color: var(--c-accent);
}
.spark-area {
  fill: currentColor;
  opacity: 0.12;
}
.spark-line {
  fill: none;
  stroke: currentColor;
  stroke-width: 1.8;
  stroke-linejoin: round;
  stroke-linecap: round;
}
</style>
