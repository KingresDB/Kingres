<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The steps that an action needs, in order, on the page of the action: each is done or to do, the first one to do is marked as the
// one to take now, and a step that can be taken in place (`fix`) has its button right there (RemedyAction); a step that has to be done
// elsewhere has a link. A page can put its own control into a step with the slot named by the step's id. It makes no call itself.
import AppIcon from './AppIcon.vue'
import PrereqLink from './PrereqLink.vue'
import RemedyAction from './RemedyAction.vue'
import type { RouteLocationRaw } from 'vue-router'
import type { OperationId } from '@/api/roles'
import { requiredRoleFor } from '@/api/roles'
import { fixOp } from '@/lib/remedies/fixes'
import type { RemedyFix } from '@/lib/remedies'
import { useSessionStore } from '@/stores/session'

export interface ChecklistItem {
  id: string
  title: string
  /** What the step is for, or why it is not done. */
  detail?: string
  done: boolean
  /** The step taken in place. */
  fix?: RemedyFix
  /** The page where the step is done, when it cannot be done in place; with `op`, a role that may not take it is told who can. */
  to?: RouteLocationRaw
  toLabel?: string
  op?: OperationId
}

defineProps<{ items: ChecklistItem[]; label: string }>()
const emit = defineEmits<{ fixed: [] }>()
const session = useSessionStore()
</script>

<template>
  <ol class="checklist" :aria-label="label" data-testid="prereq-checklist">
    <li
      v-for="(item, i) in items"
      :key="item.id"
      :class="{
        done: item.done,
        current: !item.done && items.findIndex((x) => !x.done) === i,
      }"
      :aria-current="!item.done && items.findIndex((x) => !x.done) === i ? 'step' : undefined"
      :data-testid="`check-${item.id}`"
    >
      <AppIcon :name="item.done ? 'check' : 'circle'" :size="18" />
      <span class="text">
        <strong>{{ item.title }}</strong>
        <span class="sr-only">{{ item.done ? ' (done)' : ' (to do)' }}</span>
        <span v-if="item.detail" class="muted">{{ item.detail }}</span>
        <slot :name="item.id" :item="item" />
      </span>
      <span v-if="!item.done" class="act">
        <RemedyAction v-if="item.fix" :fix="item.fix" @fixed="emit('fixed')" />
        <span
          v-if="item.fix && !session.can(fixOp(item.fix))"
          class="muted"
          :data-testid="`check-role-${item.id}`"
          >Needs the {{ requiredRoleFor(fixOp(item.fix)) }} cluster role</span
        >
        <PrereqLink v-if="item.to" :to="item.to" :op="item.op">{{
          item.toLabel ?? 'Open'
        }}</PrereqLink>
      </span>
    </li>
  </ol>
</template>

<style scoped>
.checklist {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--s-3);
}
.checklist li {
  display: flex;
  align-items: flex-start;
  gap: var(--s-3);
  color: var(--c-text-muted);
}
.checklist li.current {
  color: var(--c-text);
}
.text {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
}
.act {
  display: flex;
  gap: var(--s-2);
  align-items: center;
}
</style>
