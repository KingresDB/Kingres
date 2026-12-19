<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The repositories of backups (contract 0.49.0): add one (a directory or a bucket, sealed or not), set the keys of a bucket, check the recovery sheet of an encrypted one,
// probe it from every server, see the retention plan and expire by it. Nothing here shows a key: the page says which servers hold them and nothing more.
import { ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import SafeName from '@/components/SafeName.vue'
import TableWrap from '@/components/TableWrap.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import AppDialog from '@/components/AppDialog.vue'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import CreateRepositoryDialog from './CreateRepositoryDialog.vue'
import RepositoryKeysDialog from './RepositoryKeysDialog.vue'
import CheckKeyDialog from './CheckKeyDialog.vue'
import RetentionDialog from './RetentionDialog.vue'
import { useResumeDialog } from '@/composables/useResumeDialog'
import { endpoints } from '@/api/endpoints'
import { keys, useBackupRepositories } from '@/api/queries'
import type { components } from '@/api/schema'
import { formatDateTime } from '@/lib/format'
import { plainRepositoryText, repositoryWarningText } from '@/lib/backup-text'

type Repo = components['schemas']['BackupRepository']
type Plan = components['schemas']['BackupExpirePlan']
const repos = useBackupRepositories()
const adding = ref(false)
// The way back from a step the dialog sent the person to opens it again, with what they had typed.
useResumeDialog(
  () => 'create-repository',
  () => (adding.value = true),
)
const settingKeys = ref<Repo | null>(null)
const checkingKey = ref<Repo | null>(null)
const probing = ref<Repo | null>(null)
const editingRetention = ref<Repo | null>(null)
useResumeDialog(
  () => repos.items.value.map((r) => `retention:${r.id}`),
  (key) => {
    editingRetention.value = repos.items.value.find((r) => `retention:${r.id}` === key) ?? null
  },
)
const expiring = ref<Repo | null>(null)
const deleting = ref<Repo | null>(null)
const client = useQueryClient()
/** A repository whose key the cluster keeps (shared-key): deleting it releases that key. */
function holdsKey(r: Repo): boolean {
  return r.encryption === 'shared-key'
}
function askDelete(r: Repo): void {
  remove.reset()
  deleting.value = r
}
const remove = useMutation({
  mutationFn: (r: Repo) => endpoints.deleteBackupRepository(r.id),
  onSuccess: async () => {
    deleting.value = null
    await client.invalidateQueries({ queryKey: keys.backup })
  },
})
const plan = ref<{ repo: Repo; plan?: Plan; error?: unknown } | null>(null)

async function showPlan(repo: Repo): Promise<void> {
  plan.value = { repo }
  try {
    plan.value = { repo, plan: await endpoints.expireBackupsDryRun(repo.id) }
  } catch (error) {
    plan.value = { repo, error }
  }
}
/** A new bucket has no keys and cannot be written to: the keys are asked for at once. */
function afterCreate(r: Repo): void {
  if (r.kind === 's3') settingKeys.value = r
}
/** What the repository says of its keys, in words: where they are and since when. */
function keysLine(r: Repo): string {
  const c = r.credentials
  if (!c || c.generation === 0) return 'no keys set'
  const on = c.servers.filter((s) => s.state === 'ok').length
  const by = c.changedBy ? `, last changed by ${c.changedBy}` : ''
  return `set on ${on} of ${c.servers.length} servers, generation ${c.generation}${by}`
}
function failedStep(r: Repo): string {
  for (const s of Array.isArray(r.lastProbe) ? r.lastProbe : []) {
    const bad = s.steps.find((x) => !x.ok)
    if (!s.ok && bad) return `${s.serverId}: ${bad.name}${bad.error ? ': ' + bad.error : ''}`
  }
  return ''
}
</script>

<template>
  <div class="stack" data-testid="backup-repositories">
    <div class="row">
      <GateButton
        op="createBackupRepository"
        variant="primary"
        data-testid="add-repository"
        @click="adding = true"
        >Add a repository</GateButton
      >
    </div>
    <QueryBoundary
      :loading="repos.query.isPending.value"
      :error="repos.query.error.value"
      :empty="repos.items.value.length === 0"
      empty-title="No repository yet"
      empty-icon="backup"
      empty-hint="A repository is a directory that every server mounts at the same path. Add one, then probe it."
      @retry="repos.query.refetch()"
    >
      <TableWrap>
        <table class="table">
          <caption class="sr-only">
            Repositories of backups
          </caption>
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Directory</th>
              <th scope="col">State</th>
              <th scope="col">Sealed, keys</th>
              <th scope="col">Last probe</th>
              <th scope="col">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in repos.items.value" :key="r.id" :data-testid="`repository-${r.id}`">
              <td><SafeName :value="r.name" :max="60" /></td>
              <td>
                <SafeName v-if="r.directory" :value="r.directory" :max="120" />
                <SafeName
                  v-else-if="r.s3"
                  :value="`${r.s3.endpoint} / ${r.s3.bucket}${r.s3.prefix ? '/' + r.s3.prefix : ''}`"
                  :max="120"
                />
              </td>
              <td>
                <span
                  class="badge"
                  :class="
                    r.state === 'ready'
                      ? 'tone-ok'
                      : r.state === 'new'
                        ? 'tone-info'
                        : 'tone-danger'
                  "
                  >{{ r.state }}</span
                >
                <div v-if="r.stateDetail" class="muted">
                  <SafeName :value="plainRepositoryText(r.stateDetail)" kind="text" :max="200" />
                </div>
                <ul v-if="r.warnings?.length" class="muted">
                  <li v-for="w in r.warnings" :key="w">
                    <SafeName :value="repositoryWarningText(w)" kind="text" :max="200" />
                  </li>
                </ul>
              </td>
              <td :data-testid="`keys-${r.id}`">
                <span class="badge" :class="r.encryption === 'none' ? 'tone-warning' : 'tone-ok'">{{
                  r.encryption === 'none' ? 'not sealed' : r.encryption
                }}</span>
                <div v-if="r.credentials" class="muted">{{ keysLine(r) }}</div>
                <div
                  v-if="r.credentialsMissing"
                  class="tone-warning"
                  role="status"
                  data-testid="credentials-missing"
                >
                  <span aria-hidden="true">&#9650;</span> A server holds no keys of this repository
                  (or an older set). Set the keys again; the task sends them to every server.
                </div>
                <div v-if="r.encryption !== 'none'" class="muted">
                  <template v-if="r.keySheetCheckedAt">
                    sheet checked {{ formatDateTime(r.keySheetCheckedAt) }}
                  </template>
                  <template v-else>sheet not checked</template>
                </div>
              </td>
              <td>
                <template v-if="r.lastProbeAt">{{ formatDateTime(r.lastProbeAt) }}</template>
                <template v-else>never</template>
                <div v-if="failedStep(r)" class="muted" data-testid="probe-failure">
                  <SafeName :value="failedStep(r)" kind="text" :max="200" />
                </div>
              </td>
              <td class="row">
                <GateButton
                  v-if="r.kind === 's3'"
                  op="setBackupRepositoryCredentials"
                  small
                  @click="settingKeys = r"
                  >Set the keys</GateButton
                >
                <GateButton
                  v-if="r.encryption && r.encryption !== 'none'"
                  op="checkBackupKey"
                  small
                  @click="checkingKey = r"
                  >Check the key</GateButton
                >
                <GateButton op="probeBackupRepository" small @click="probing = r">Probe</GateButton>
                <GateButton op="setBackupRetention" small @click="editingRetention = r"
                  >Retention policy</GateButton
                >
                <GateButton op="expireBackups" small @click="showPlan(r)"
                  >Retention plan</GateButton
                >
                <GateButton op="expireBackups" small @click="expiring = r">Expire now</GateButton>
                <GateButton
                  op="deleteBackupRepository"
                  small
                  variant="danger"
                  :data-testid="`delete-repository-${r.id}`"
                  @click="askDelete(r)"
                  >Delete</GateButton
                >
              </td>
            </tr>
          </tbody>
        </table>
      </TableWrap>
      <button
        v-if="repos.query.hasNextPage.value"
        type="button"
        class="btn"
        @click="repos.query.fetchNextPage()"
      >
        Load more
      </button>
    </QueryBoundary>

    <CreateRepositoryDialog v-if="adding" @close="adding = false" @created="afterCreate" />
    <RepositoryKeysDialog
      v-if="settingKeys"
      :repository="settingKeys"
      @close="settingKeys = null"
    />
    <CheckKeyDialog v-if="checkingKey" :repository="checkingKey" @close="checkingKey = null" />
    <RetentionDialog
      v-if="editingRetention"
      :repository="editingRetention"
      @close="editingRetention = null"
    />
    <TaskActionDialog
      v-if="probing"
      title="Probe the repository"
      confirm-label="Probe"
      :start="() => endpoints.probeBackupRepository(probing!.id)"
      :invalidate="[keys.backup]"
      @close="probing = null"
    >
      <p>
        Every server writes, reads, lists and deletes a small object in
        <SafeName :value="probing.name" :max="60" />, and the first checks the identity of the
        cluster. The repository is ready only when every server has done it.
      </p>
    </TaskActionDialog>
    <TaskActionDialog
      v-if="expiring"
      title="Expire old backups"
      confirm-label="Expire"
      danger
      :start="() => endpoints.expireBackups(expiring!.id)"
      :invalidate="[keys.backup]"
      @close="expiring = null"
    >
      <p>
        Removes the backups of <SafeName :value="expiring.name" :max="60" /> that its retention
        policy no longer keeps, whole chains at a time, and then the WAL that nothing needs. Read
        the plan first.
      </p>
    </TaskActionDialog>
    <ConfirmDialog
      v-if="deleting"
      title="Delete the repository"
      confirm-label="Delete"
      danger
      :type-to-confirm="holdsKey(deleting) ? deleting.name : undefined"
      :busy="remove.isPending.value"
      @confirm="remove.mutate(deleting)"
      @cancel="deleting = null"
    >
      <p>
        <SafeName :value="deleting.name" :max="60" /> is removed from the cluster, together with its
        backup lineages, the rows of its expired or failed backups, its finished runs and its
        retention policy. Its files in the directory or the bucket are not deleted. It is refused
        while backup is switched on and the archive goes to it, while a schedule or a restore point
        needs it, or while it holds backups that the retention policy still keeps.
      </p>
      <p v-if="holdsKey(deleting)" role="alert" data-testid="delete-releases-key">
        <strong>The key is released too.</strong> The cluster keeps the key of this repository and
        deleting the repository removes it from the credential store. Sealed files that are still in
        the directory or the bucket can then be read only with the recovery sheet. Type the name of
        the repository below to confirm that you have it.
      </p>
      <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
    </ConfirmDialog>
    <AppDialog v-if="plan" title="Retention plan" wide @close="plan = null">
      <ProblemNotice v-if="plan.error" :error="plan.error" />
      <p v-else-if="!plan.plan" role="status">Reading the plan.</p>
      <div v-else class="stack" data-testid="retention-plan">
        <p>
          <strong>{{ plan.plan.expired.length }}</strong> backup{{
            plan.plan.expired.length === 1 ? '' : 's'
          }}
          would go, <strong>{{ plan.plan.kept.length }}</strong> stay and
          <strong>{{ plan.plan.walFilesDeleted }}</strong> WAL file{{
            plan.plan.walFilesDeleted === 1 ? '' : 's'
          }}
          would be deleted. Nothing is deleted by this plan.
        </p>
        <h3>Kept</h3>
        <ul>
          <li v-for="k in plan.plan.kept" :key="k">
            <code>{{ k }}</code> <span class="muted">{{ plan.plan.reasons?.[k] }}</span>
          </li>
        </ul>
        <h3>Would go</h3>
        <ul>
          <li v-for="k in plan.plan.expired" :key="k">
            <code>{{ k }}</code> <span class="muted">{{ plan.plan.reasons?.[k] }}</span>
          </li>
        </ul>
      </div>
      <template #footer>
        <button type="button" class="btn" @click="plan = null">Close</button>
      </template>
    </AppDialog>
  </div>
</template>
