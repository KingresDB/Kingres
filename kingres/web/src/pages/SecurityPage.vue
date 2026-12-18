<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Security: roles, grant matrix, network access rules and the audit log. Panel accounts are
// PostgreSQL roles; the cluster role decides what a role can do in the panel.
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import RoleNote from '@/components/RoleNote.vue'
import TabBar from '@/components/TabBar.vue'
import { keepReturn } from '@/lib/return-to'
import RolesPanel from '@/components/security/RolesPanel.vue'
import GrantsPanel from '@/components/security/GrantsPanel.vue'
import NetworkPanel from '@/components/security/NetworkPanel.vue'
import LdapSecretsPanel from '@/components/security/LdapSecretsPanel.vue'
import AuditPanel from '@/components/security/AuditPanel.vue'
import CaEscrowPanel from '@/components/security/CaEscrowPanel.vue'
import StoredSecretsPanel from '@/components/security/StoredSecretsPanel.vue'
import { useHashScroll } from '@/composables/useHashScroll'
import { useSessionStore } from '@/stores/session'
import type { OperationId } from '@/api/operations.generated'

const session = useSessionStore()
useHashScroll()
// Each section is shown to the roles that may call its operation, as the API decides: the stored secrets need
// kingres_ops, the others kingres_admin (the escrow of the certificate authority key: contract 0.26.0).
const tabs = computed(() =>
  [
    { id: 'roles', label: 'Roles', op: 'listRoles' },
    { id: 'access', label: 'Access', op: 'listGrants' },
    { id: 'network', label: 'Network access', op: 'getNetworkAccess' },
    { id: 'ca', label: 'Certificate authority', op: 'getCaEscrow' },
    { id: 'secrets', label: 'Stored secrets', op: 'listSecrets' },
    { id: 'audit', label: 'Audit log', op: 'listAuditEvents' },
  ]
    .filter((t) => session.can(t.op as OperationId))
    .map(({ id, label }) => ({ id, label })),
)
// `?tab=roles|access|network|ca|secrets|audit` opens a section (a link of another page uses it); a section that the role
// may not read is not opened, the first one that it may read is.
const route = useRoute()
const router = useRouter()
// No section that the role may read (the session just ended): none is opened, so no panel asks the server for
// its data after a sign-out.
const first = computed(() => tabs.value[0]?.id ?? '')
const tab = computed({
  get: () => {
    const t = route.query.tab
    return tabs.value.some((x) => x.id === t) ? (t as string) : first.value
  },
  set: (id: string) => {
    void router.replace({ query: keepReturn(route.query, id === first.value ? {} : { tab: id }) })
  },
})
</script>

<template>
  <PageHeader
    title="Security"
    subtitle="Accounts, access to data, allowed networks and the audit trail."
  />
  <RoleNote
    op="listRoles"
    what="The other sections (roles, access, network access, the certificate authority and the audit log)"
  />
  <TabBar v-model="tab" :tabs="tabs" label="Security sections" />
  <div v-if="tab" :id="`panel-${tab}`" role="tabpanel" :aria-labelledby="`tab-${tab}`">
    <RolesPanel v-if="tab === 'roles'" />
    <GrantsPanel v-else-if="tab === 'access'" />
    <template v-else-if="tab === 'network'">
      <NetworkPanel />
      <LdapSecretsPanel />
    </template>
    <CaEscrowPanel v-else-if="tab === 'ca'" />
    <StoredSecretsPanel v-else-if="tab === 'secrets'" />
    <AuditPanel v-else-if="tab === 'audit'" />
  </div>
</template>
