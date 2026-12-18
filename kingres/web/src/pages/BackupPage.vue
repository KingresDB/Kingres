<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Backup and restore (contract 0.49.0, phase 22): the state of archiving, the repositories, the archive, the backups with their chains and the verification, the schedules and
// the restore points, and the settings. While the feature is off only the overview and the settings answer, so the other tabs say that and ask for nothing. Every tab has its
// own off, error and empty state. The Restore tab plans and starts the restore of a table or a database under a new name, of an instance of a group that lost every copy, and of the whole cluster to a restore point, and resumes, rolls back or cleans up a restore.
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import PageHeader from '@/components/PageHeader.vue'
import GateButton from '@/components/GateButton.vue'
import EnableBackupFlow from '@/components/backup/EnableBackupFlow.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import RoleNote from '@/components/RoleNote.vue'
import TabBar from '@/components/TabBar.vue'
import { keepReturn } from '@/lib/return-to'
import BackupSetupGuide from '@/components/backup/BackupSetupGuide.vue'
import OverviewTab from '@/components/backup/OverviewTab.vue'
import RepositoriesTab from '@/components/backup/RepositoriesTab.vue'
import ArchiveTab from '@/components/backup/ArchiveTab.vue'
import BackupsTab from '@/components/backup/BackupsTab.vue'
import SchedulesTab from '@/components/backup/SchedulesTab.vue'
import RestoreTab from '@/components/backup/RestoreTab.vue'
import SettingsTab from '@/components/backup/SettingsTab.vue'
import { useBackupOverview } from '@/api/queries'

const route = useRoute()
const router = useRouter()
const overview = useBackupOverview()
const enabled = computed(() => overview.data.value?.enabled === true)
const switching = ref(false)

const TABS = [
  { id: 'overview', label: 'Overview' },
  { id: 'repositories', label: 'Repositories' },
  { id: 'archive', label: 'Archive' },
  { id: 'backups', label: 'Backups' },
  { id: 'schedules', label: 'Schedules and restore points' },
  { id: 'restore', label: 'Restore' },
  { id: 'settings', label: 'Settings' },
]
const tab = computed({
  get: () => {
    const t = route.query.tab
    return TABS.some((x) => x.id === t) ? (t as string) : 'overview'
  },
  set: (id: string) => {
    void router.replace({ query: keepReturn(route.query, id === 'overview' ? {} : { tab: id }) })
  },
})
</script>

<template>
  <PageHeader
    title="Backup"
    subtitle="Backups, the WAL archive, restore points and their schedules."
  />
  <TabBar v-model="tab" :tabs="TABS" label="Backup" />
  <div :id="`panel-${tab}`" role="tabpanel" :aria-labelledby="`tab-${tab}`">
    <QueryBoundary
      :loading="overview.isPending.value"
      :error="overview.error.value"
      @retry="overview.refetch()"
    >
      <div class="stack-lg">
        <BackupSetupGuide v-if="tab === 'overview' && overview.data.value" :enabled="enabled" />
        <section v-if="!enabled && tab !== 'settings'" class="card stack" data-testid="backup-off">
          <h2>Backup is not switched on</h2>
          <p>
            Nothing is archived and no backup is taken. While it is off only this overview and the
            settings answer; the other tabs show what they hold once it is on. The repositories, the
            backups, the schedules and the restore points are not read.
          </p>
          <p class="muted">
            Switching it on writes the archive parameters of every instance and reloads them. It
            offers the restart that archiving needs and never takes it by itself. It needs a
            repository first; the dialog lets you add one.
          </p>
          <RoleNote op="enableBackup" what="Switching backup on" />
          <div class="row">
            <GateButton
              op="enableBackup"
              variant="primary"
              data-testid="enable-backup"
              @click="switching = true"
              >Switch backup on</GateButton
            >
          </div>
        </section>
        <EnableBackupFlow v-if="switching" @close="switching = false" />
        <template v-else-if="overview.data.value">
          <OverviewTab v-if="tab === 'overview'" :overview="overview.data.value" />
          <RepositoriesTab v-else-if="tab === 'repositories'" />
          <ArchiveTab v-else-if="tab === 'archive'" />
          <BackupsTab v-else-if="tab === 'backups'" />
          <SchedulesTab v-else-if="tab === 'schedules'" />
          <RestoreTab v-else-if="tab === 'restore'" />
          <SettingsTab v-else />
        </template>
      </div>
    </QueryBoundary>
  </div>
</template>
