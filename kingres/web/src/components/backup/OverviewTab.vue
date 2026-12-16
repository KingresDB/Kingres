<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The overview of backup and restore (contract 0.49.0): whether backups are paused, the repositories and their state, whether archiving waits for a restart (the card says
// what the restart costs; nothing restarts by itself) and the last runs. The card lists every staged change of the instances, because a restart takes all of them.
import { computed, ref } from 'vue'
import GateButton from '@/components/GateButton.vue'
import DisableBackupDialog from '@/components/backup/DisableBackupDialog.vue'
import RestartPendingDialog from '@/components/config/RestartPendingDialog.vue'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import { useBackupRuns } from '@/api/queries'
import type { components } from '@/api/schema'
import { formatDateTime } from '@/lib/format'

type Overview = components['schemas']['BackupOverview']
const props = defineProps<{ overview: Overview }>()
// The run list answers 409 while backup is off: it is not asked then.
const runs = useBackupRuns(() => props.overview.enabled)
const disabling = ref(false)
const restarting = ref(false)
// The servers of the restart are fixed when the dialog opens: the card disappears from the overview as soon as the first instance
// has restarted, and the dialog (with the progress of its task) must not go with it (C18).
const restartServerIds = ref<string[]>([])
function openRestart(): void {
  restartServerIds.value = [...(card.value?.serverIds ?? [])]
  restarting.value = true
}
const runTone = (state: string): string =>
  state === 'complete'
    ? 'tone-ok'
    : state === 'running'
      ? 'tone-info'
      : state === 'partial'
        ? 'tone-warning'
        : 'tone-danger'
/** A partial run is said as such: some groups were backed up and some were not. */
const runLabel = (state: string): string =>
  state === 'partial' ? 'Partial: some groups were not backed up' : state
const lastRuns = computed(() => runs.items.value.slice(0, 5))
const card = computed(() => props.overview.archiving?.restart)
const staged = computed(() => (card.value?.staged ?? []).filter((s) => s.name !== 'archive_mode'))
</script>

<template>
  <div class="stack-lg" data-testid="backup-overview">
    <p v-if="overview.paused" class="tone-warning notice" role="status" data-testid="backup-paused">
      <span aria-hidden="true">&#9650;</span> Backups are paused (a restore is under way). Nothing
      starts until they are not.
    </p>

    <section class="card" aria-labelledby="bk-archiving">
      <h2 id="bk-archiving">Archiving</h2>
      <p v-if="overview.archiving?.state === 'active'" data-testid="archiving-active">
        <span class="badge tone-ok"><span aria-hidden="true">&#10003;</span> Active</span> Every
        instance archives its WAL to the repository.
      </p>
      <template v-else-if="card">
        <p data-testid="archiving-waiting">
          <span class="badge tone-warning"
            ><span aria-hidden="true">&#9650;</span> Waiting for a restart</span
          >
          Archiving needs a restart of {{ card.steps.length }} instance{{
            card.steps.length === 1 ? '' : 's'
          }}. The change is staged and reloaded; PostgreSQL reads <code>archive_mode</code> only at
          a restart, and nothing restarts by itself.
        </p>
        <p
          v-if="card.downtimeGroups.length"
          class="tone-warning notice"
          data-testid="archiving-downtime"
        >
          <span aria-hidden="true">&#9650;</span> The primary of group{{
            card.downtimeGroups.length === 1 ? '' : 's'
          }}
          {{ card.downtimeGroups.join(', ') }} restarts: those groups are down while it does.
        </p>
        <ol class="stack" data-testid="archiving-steps">
          <li v-for="s in card.steps" :key="`${s.serverId}-${s.instanceId}`">
            <SafeName :value="s.serverId" :max="60" /> instance {{ s.instanceId }}, group
            {{ s.group }}, {{ s.role }}<span v-if="s.downtime">, downtime</span>
          </li>
        </ol>
        <div class="row">
          <GateButton
            op="restartPendingInstances"
            variant="danger"
            data-testid="restart-archiving"
            @click="openRestart"
            >Restart these instances now</GateButton
          >
          <span class="muted"
            >The restart is the existing one of the configuration: you acknowledge the downtime
            first, and it takes the staged changes listed below as well.</span
          >
        </div>
        <p v-if="staged.length" class="muted" data-testid="archiving-staged">
          The restart also applies other staged changes: {{ staged.map((s) => s.name).join(', ') }}.
        </p>
      </template>
      <p v-else class="muted">The state of archiving is not known yet.</p>
    </section>

    <section class="card" aria-labelledby="bk-repos">
      <h2 id="bk-repos">Repositories</h2>
      <p v-if="!overview.repositories?.length" class="muted" data-testid="no-repositories">
        There is no repository. Add one in the Repositories tab; backups need one.
      </p>
      <ul v-else class="stack">
        <li v-for="r in overview.repositories" :key="r.id">
          <SafeName :value="r.name" :max="60" />
          <span class="badge" :class="r.state === 'ready' ? 'tone-ok' : 'tone-warning'">{{
            r.state
          }}</span>
        </li>
      </ul>
    </section>

    <section class="card" aria-labelledby="bk-runs">
      <h2 id="bk-runs">Latest runs</h2>
      <!-- The list is not asked while backup is off, so its query stays pending: say so instead of showing the loading skeleton for ever. -->
      <p v-if="!overview.enabled" class="muted" data-testid="backup-runs-off">
        Backup is off, so there are no runs to show.
      </p>
      <QueryBoundary
        v-else
        :loading="runs.query.isPending.value"
        :error="runs.query.error.value"
        :empty="lastRuns.length === 0"
        empty-title="No backup has been taken yet"
        empty-hint="Take the first one in the Backups tab, or add a schedule."
        @retry="runs.query.refetch()"
      >
        <TableWrap>
          <table class="table">
            <caption class="sr-only">
              Latest backup runs
            </caption>
            <thead>
              <tr>
                <th scope="col">Started</th>
                <th scope="col">Kind</th>
                <th scope="col">Started by</th>
                <th scope="col">State</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in lastRuns" :key="r.id">
                <td>{{ formatDateTime(r.startedAt) }}</td>
                <td>{{ r.kind }}</td>
                <td>{{ r.trigger }}</td>
                <td>
                  <span
                    class="badge"
                    :class="runTone(r.state)"
                    :data-testid="`run-state-${r.id}`"
                    >{{ runLabel(r.state) }}</span
                  >
                </td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </QueryBoundary>
    </section>

    <section v-if="overview.enabled" class="card" aria-labelledby="bk-off">
      <h2 id="bk-off">Switch backup off</h2>
      <p class="muted">
        Stops archiving and breaks the chain of every lineage; nothing in a repository is deleted.
        Each instance drops the WAL it would have archived (the journal counts it) and reports
        <code>archive_mode</code> as waiting for a restart; the restart ends the rest.
      </p>
      <GateButton
        op="disableBackup"
        variant="danger"
        data-testid="disable-backup"
        @click="disabling = true"
        >Switch backup off</GateButton
      >
    </section>
    <DisableBackupDialog v-if="disabling" @close="disabling = false" />
    <RestartPendingDialog
      v-if="restarting"
      :server-ids="restartServerIds"
      @close="restarting = false"
    />
  </div>
</template>
