<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Adds a role to the list of trusted table owners (issue 57, cluster setting `analytics.trustedOwners`). Trusting a role is never one
// click: the person picks an existing role (not a superuser, not a cluster role, not listed already), reads what trust means, and types
// the name of the role. A role that cannot log in is a group, so the person confirms that too (`allowGroupRole`).
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import SafeName from '@/components/SafeName.vue'
import { endpoints } from '@/api/endpoints'
import { useClusterSettings, useRoles } from '@/api/queries'

const props = defineProps<{ role?: string }>()
const emit = defineEmits<{ close: []; done: [role: string] }>()

const client = useQueryClient()
const settings = useClusterSettings()
const roles = useRoles()

const CLUSTER_ROLES = ['kingres_readonly', 'kingres_stats', 'kingres_ops', 'kingres_admin']
const chosen = ref(props.role ?? '')
const allowGroup = ref(false)

/** The roles that may be listed: existing, not a superuser, not a cluster role, not listed already. */
const candidates = computed(() => {
  const listed = new Set(settings.data.value?.analytics?.trustedOwners ?? [])
  return (roles.data.value?.items ?? [])
    .filter((r) => !r.isSuperuser && !CLUSTER_ROLES.includes(r.name) && !listed.has(r.name))
    .map((r) => r.name)
    .sort()
})
const options = computed(() =>
  chosen.value && !candidates.value.includes(chosen.value)
    ? [chosen.value, ...candidates.value]
    : candidates.value,
)
const info = computed(() => (roles.data.value?.items ?? []).find((r) => r.name === chosen.value))
const isGroup = computed(() => info.value !== undefined && !info.value.canLogin)

const add = useMutation({
  mutationFn: () =>
    endpoints.updateClusterSettings({
      analytics: {
        trustedOwners: { add: [chosen.value], ...(isGroup.value ? { allowGroupRole: true } : {}) },
      },
    }),
  onSuccess: async () => {
    await client.invalidateQueries()
    emit('done', chosen.value)
  },
})

// With no role chosen the typed text can never match, and a click that gets through anyway does nothing.
const expected = computed(() => chosen.value || '(choose a role first)')
function confirm(): void {
  if (!chosen.value || (isGroup.value && !allowGroup.value)) return
  add.mutate()
}
</script>

<template>
  <ConfirmDialog
    title="Trust this table owner?"
    confirm-label="Trust owner"
    danger
    :type-to-confirm="expected"
    :busy="add.isPending.value"
    @cancel="emit('close')"
    @confirm="confirm"
  >
    <p class="notice tone-danger" role="alert" data-testid="trust-owner-warning">
      <span aria-hidden="true">&#10006;</span>
      <span>
        A listed role can, through the objects it owns on its tables, run statements with the rights
        of the service role, which is a superuser. List only a role that you would give superuser
        access to. A listed role is trusted together with everyone who can become it.
      </span>
    </p>
    <label class="field">
      <span>Role</span>
      <select v-model="chosen" class="input" data-testid="trust-owner-role">
        <option value="" disabled>Choose a role</option>
        <option v-for="n in options" :key="n" :value="n">{{ n }}</option>
      </select>
    </label>
    <label v-if="isGroup" class="check" data-testid="trust-owner-group">
      <input v-model="allowGroup" type="checkbox" />
      <span>
        <SafeName :value="chosen" kind="name" :max="60" /> cannot log in, so it is a group. I mean
        to trust everyone who can become it.
      </span>
    </label>
    <ProblemNotice v-if="add.error.value" :error="add.error.value" />
  </ConfirmDialog>
</template>
