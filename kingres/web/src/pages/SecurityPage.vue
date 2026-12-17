<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Security: roles, grant matrix, network access rules and the audit log. Panel accounts are
// PostgreSQL roles; the cluster role decides what a role can do in the panel.
import { computed, ref } from 'vue'
import PageHeader from '@/components/PageHeader.vue'
import TabBar from '@/components/TabBar.vue'
import RolesPanel from '@/components/security/RolesPanel.vue'
import GrantsPanel from '@/components/security/GrantsPanel.vue'
import NetworkPanel from '@/components/security/NetworkPanel.vue'
import LdapSecretsPanel from '@/components/security/LdapSecretsPanel.vue'
import AuditPanel from '@/components/security/AuditPanel.vue'
import CaEscrowPanel from '@/components/security/CaEscrowPanel.vue'
import StoredSecretsPanel from '@/components/security/StoredSecretsPanel.vue'
import { useSessionStore } from '@/stores/session'
import type { OperationId } from '@/api/operations.generated'

const session = useSessionStore()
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
// The first tab the role may open, chosen again whenever the tabs change (the role may be known only after the page is made); a tab the person
// picked stays while it is still offered.
const picked = ref('')
const tab = computed({
  get: () =>
    tabs.value.some((t) => t.id === picked.value) ? picked.value : (tabs.value[0]?.id ?? ''),
  set: (id: string) => {
    picked.value = id
  },
})
</script>

<template>
  <PageHeader
    title="Security"
    subtitle="Accounts, access to data, allowed networks and the audit trail."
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
