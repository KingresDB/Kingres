<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Extensions of the cluster (contract 0.35.0, phase 15), under Settings: the registry with the state of its files on every server,
// the preload list with its restart plan, and the history of changes. kingres_readonly can read; changing the preload list needs
// kingres_admin. The switches of one database are in the Extensions tab of that database.
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import RoleNote from '@/components/RoleNote.vue'
import TabBar from '@/components/TabBar.vue'
import { keepReturn } from '@/lib/return-to'
import ClusterCatalogueTab from '@/components/extensions/ClusterCatalogueTab.vue'
import PreloadTab from '@/components/extensions/PreloadTab.vue'
import ExtensionHistoryTab from '@/components/extensions/ExtensionHistoryTab.vue'

const route = useRoute()
const router = useRouter()
const TABS = [
  { id: 'catalogue', label: 'Catalogue' },
  { id: 'preload', label: 'Preload' },
  { id: 'history', label: 'History' },
]
const tab = computed({
  get: () => {
    const t = route.query.tab
    return TABS.some((x) => x.id === t) ? (t as string) : 'catalogue'
  },
  set: (id: string) => {
    void router.replace({ query: keepReturn(route.query, id === 'catalogue' ? {} : { tab: id }) })
  },
})
</script>

<template>
  <PageHeader
    title="Extensions"
    subtitle="The registry of extensions, the preload libraries and their history."
  />
  <RoleNote op="setPreloadLibraries" what="Changing the preload list" />
  <TabBar v-model="tab" :tabs="TABS" label="Extensions" />
  <div :id="`panel-${tab}`" role="tabpanel" :aria-labelledby="`tab-${tab}`">
    <ClusterCatalogueTab v-if="tab === 'catalogue'" />
    <PreloadTab v-else-if="tab === 'preload'" />
    <ExtensionHistoryTab v-else />
  </div>
</template>
