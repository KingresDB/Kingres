<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
import type { EnableBackupDraft } from './enable-backup-draft'
// Switches backup on (contract 0.49.0, enableBackup). Switching on is two acts and this dialog is the first: it stages the archive parameters on every server and reloads every
// instance; PostgreSQL reads archive_mode only at a restart, so archiving works after the restart that the overview then offers, and nothing restarts by itself. The dialog asks
// which restore points the site wants and has no pre-filled answer (R-P22-1), and, for a server whose WAL is on the shared WAL device, an exit level or an acknowledgement (R-P22-3).
import { computed, reactive, ref } from 'vue'
import FormField from '@/components/FormField.vue'
import GateButton from '@/components/GateButton.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useBackupRepositories, useBackupSettings, useServers } from '@/api/queries'
import type { components } from '@/api/schema'

type Policy = components['schemas']['BackupWalDevicePolicy']
const props = defineProps<{ draft?: EnableBackupDraft }>()
const emit = defineEmits<{ close: []; done: []; 'add-repository': [] }>()
const repositories = useBackupRepositories()
const servers = useServers()
const backupSettings = useBackupSettings()
// the allowance of the archive backlog in the size of the WAL device (setting archive.walAllowanceSegments, segments of 16 MiB for each instance)
const allowanceSegments = computed(
  () => backupSettings.data.value?.archive?.walAllowanceSegments ?? 64,
)
const allowanceText = computed(() => {
  const mib = allowanceSegments.value * 16
  return mib >= 1024 ? `${(mib / 1024).toFixed(mib % 1024 ? 1 : 0)} GiB` : `${mib} MiB`
})

const INTERVALS = [
  { minutes: 5, text: 'every 5 minutes' },
  { minutes: 15, text: 'every 15 minutes' },
  { minutes: 30, text: 'every 30 minutes' },
  { minutes: 60, text: 'every hour' },
  { minutes: 360, text: 'every 6 hours' },
  { minutes: 1440, text: 'every day' },
]
const form =
  props.draft?.form ??
  reactive({
    repositoryId: null as number | null,
    mode: '' as '' | 'aroundBackupsOnly' | 'interval',
    everyMinutes: 30,
    acknowledgeReload: false,
  })
// one row per server: '' (the WAL is not on the shared device), 'level' or 'acknowledge'
const wal =
  props.draft?.wal ??
  reactive<Record<string, { choice: '' | 'level' | 'acknowledge'; percent: number }>>({})
const errors = ref<Record<string, string>>({})
const serverIds = computed(() => (servers.data.value?.items ?? []).map((s) => s.id))
const repoItems = computed(() => repositories.items.value)
const chosenRepo = computed(
  () =>
    form.repositoryId ?? (repoItems.value.length === 1 ? (repoItems.value[0]?.id ?? null) : null),
)

function rowOf(id: string) {
  return (wal[id] ??= { choice: '', percent: 80 })
}
const policy = computed<Policy[]>(() =>
  serverIds.value.flatMap((id): Policy[] => {
    const r = rowOf(id)
    if (r.choice === 'level') return [{ serverId: id, autoAbandonPercent: r.percent }]
    if (r.choice === 'acknowledge') return [{ serverId: id, acknowledgeSharedDevice: true }]
    return []
  }),
)

// what each choice gives (the recovery point of the cluster, and the pauses a day of the commit barrier it costs)
const consequence = computed(() => {
  if (form.mode === 'aroundBackupsOnly')
    return 'The cluster can be restored to the moments just before and just after each backup run, and to no moment between them. A backup run takes two restore points; each holds the commits of the whole cluster for a moment (at most the barrier budget of the settings).'
  if (form.mode === 'interval') {
    const perDay = Math.round(1440 / form.everyMinutes)
    return `The cluster can be restored to a point at most ${form.everyMinutes} minutes apart, besides the two around each backup run. That is ${perDay} restore point${perDay === 1 ? '' : 's'} a day, and as many short pauses of the commits of the whole cluster.`
  }
  return ''
})

function validate(): boolean {
  errors.value = {}
  if (chosenRepo.value === null) errors.value.repository = 'Choose the repository.'
  if (form.mode === '') errors.value.mode = 'Choose the restore points the site wants.'
  // An emptied level field holds '' (`v-model.number`): the contract takes a whole percent from 50 to 95.
  for (const id of serverIds.value) {
    const r = rowOf(id)
    if (
      r.choice === 'level' &&
      !(Number.isInteger(r.percent) && r.percent >= 50 && r.percent <= 95)
    )
      errors.value[`level:${id}`] = `The level for ${id} is a whole percent from 50 to 95.`
  }
  if (!form.acknowledgeReload) errors.value.reload = 'Confirm that every instance is reloaded.'
  return Object.keys(errors.value).length === 0
}

function body() {
  return {
    repositoryId: chosenRepo.value ?? undefined,
    acknowledgeReload: true as const,
    restorePointSchedule:
      form.mode === 'interval'
        ? { mode: 'interval' as const, everyMinutes: form.everyMinutes }
        : { mode: 'aroundBackupsOnly' as const },
    ...(policy.value.length ? { walDevicePolicy: policy.value } : {}),
  }
}
</script>

<template>
  <TaskActionDialog
    title="Switch backup on"
    confirm-label="Switch backup on"
    wide
    :validate="validate"
    :start="() => endpoints.enableBackup(body())"
    :invalidate="[keys.backup]"
    @close="emit('close')"
    @done="emit('done')"
  >
    <template #default="{ fieldErrors }">
      <div class="stack" data-testid="enable-backup-form">
        <p>
          This stages the archive on every server: it writes the archive parameters of every
          instance, adds the replication rule of the service role and reloads every instance. It
          restarts nothing. PostgreSQL reads <code>archive_mode</code> only at a restart, so
          archiving works after the restart that the overview offers; until then the instances run
          as before. Until a restart removes them, the parameters stay if you switch backup off
          again.
        </p>
        <FormField
          v-slot="slot"
          label="Repository"
          :error="errors.repository ?? fieldErrors['/repositoryId']"
          required
        >
          <select
            v-bind="slot"
            class="input"
            :value="chosenRepo ?? ''"
            @change="form.repositoryId = Number(($event.target as HTMLSelectElement).value) || null"
          >
            <option value="" disabled>Choose a repository</option>
            <option v-for="r in repoItems" :key="r.id" :value="r.id">
              {{ r.name }} ({{ r.state }})
            </option>
          </select>
        </FormField>
        <p v-if="!repoItems.length" class="tone-warning notice" data-testid="enable-no-repository">
          <span aria-hidden="true">&#9650;</span> There is no repository. A repository must exist
          before backup is switched on; it is probed from every server then.
          <GateButton
            op="createBackupRepository"
            small
            variant="primary"
            data-testid="enable-add-repository"
            @click="emit('add-repository')"
            >Add a repository</GateButton
          >
        </p>
        <fieldset class="stack" data-testid="enable-restore-points">
          <legend>Which restore points does the site want?</legend>
          <label class="check">
            <input v-model="form.mode" type="radio" name="rp-mode" value="aroundBackupsOnly" />
            <span>Only around the backups: one just before and one just after every run</span>
          </label>
          <label class="check">
            <input v-model="form.mode" type="radio" name="rp-mode" value="interval" />
            <span>Also at a fixed interval</span>
          </label>
          <select
            v-if="form.mode === 'interval'"
            v-model.number="form.everyMinutes"
            class="input"
            aria-label="Interval of the restore points"
          >
            <option v-for="i in INTERVALS" :key="i.minutes" :value="i.minutes">
              {{ i.text }}
            </option>
          </select>
          <p v-if="consequence" class="muted" data-testid="enable-consequence">{{ consequence }}</p>
          <p v-if="errors.mode" class="field-error" role="alert">{{ errors.mode }}</p>
        </fieldset>
        <fieldset v-if="serverIds.length" class="stack" data-testid="enable-wal-device">
          <legend>Servers whose WAL is on the shared WAL device</legend>
          <p class="muted">
            Leave a server alone if its WAL is not on the shared device. For a server whose WAL is,
            a repository outage fills the device for every instance on it: choose a level at which
            the archive is abandoned automatically, or acknowledge the risk.
          </p>
          <p class="muted" data-testid="enable-wal-allowance">
            The device must also have room for the archive backlog: {{ allowanceSegments }} segments
            ({{ allowanceText }}) for each instance on it, added to the size that the WAL device is
            checked against. A device without that room refuses the switch-on and the answer gives
            the sizes. The allowance is the setting <code>archive.walAllowanceSegments</code>.
          </p>
          <div v-for="id in serverIds" :key="id" class="row">
            <span class="mono">{{ id }}</span>
            <select
              v-model="rowOf(id).choice"
              class="input"
              :aria-label="`WAL device choice for ${id}`"
            >
              <option value="">Its WAL is not on the shared device</option>
              <option value="level">Abandon the archive at a level of the device</option>
              <option value="acknowledge">A repository outage may fill the device: I accept</option>
            </select>
            <input
              v-if="rowOf(id).choice === 'level'"
              v-model.number="rowOf(id).percent"
              class="input"
              type="number"
              min="50"
              max="95"
              :aria-label="`Level in percent for ${id}`"
            />
          </div>
        </fieldset>
        <p
          v-for="id in serverIds.filter((x) => errors[`level:${x}`])"
          :key="id"
          class="field-error"
          role="alert"
        >
          {{ errors[`level:${id}`] }}
        </p>
        <label class="check">
          <input v-model="form.acknowledgeReload" type="checkbox" />
          <span>Every instance is reloaded now; none is restarted by this.</span>
        </label>
        <p v-if="errors.reload" class="field-error" role="alert">{{ errors.reload }}</p>
      </div>
    </template>
  </TaskActionDialog>
</template>
