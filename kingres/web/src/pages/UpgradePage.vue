<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// Upgrade of the cluster from the console (contract 0.39.0, phase 19). One page: the state of the cluster and what every server runs, the
// newer release and its verification, the checks of the preflight with the expected pause of every group, the start (the version typed again, the backup
// confirmed), the progress of the run with pause, resume and cancel, and the release keys. Reading needs kingres_readonly; every change needs kingres_admin (the buttons
// say so). The notes of a release are text from GitHub and are shown as text, never as markup.
import { computed, ref, watch } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import PageHeader from '@/components/PageHeader.vue'
import RoleNote from '@/components/RoleNote.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import TableWrap from '@/components/TableWrap.vue'
import ReleaseNotes from '@/components/ReleaseNotes.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import GateButton from '@/components/GateButton.vue'
import SafeName from '@/components/SafeName.vue'
import AppDialog from '@/components/AppDialog.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import TaskProgress from '@/components/TaskProgress.vue'
import TypeToConfirm from '@/components/TypeToConfirm.vue'
import UpgradeUploadCard from '@/components/upgrade/UpgradeUploadCard.vue'
import UpgradeSettingsCard from '@/components/upgrade/UpgradeSettingsCard.vue'
import RetireKeyDialog from '@/components/upgrade/RetireKeyDialog.vue'
import { useHashScroll } from '@/composables/useHashScroll'
import { endpoints } from '@/api/endpoints'
import {
  upgradeKeys,
  useServers,
  useTopology,
  useUpgradeKeys,
  useUpgradeReleases,
  useUpgradeStatus,
} from '@/api/queries'
import { useTask } from '@/composables/useTask'
import type { components } from '@/api/schema'
import { isNewerForSomeServer } from '@/lib/release-version'
import { formatDateTime } from '@/lib/format'
import { isUnsupported } from '@/api/problem'

type S = components['schemas']
// A link of another page opens one section by its hash (#up-rel-h, #up-pre-h, #up-run-h, #up-keys-h, #up-set-h).
useHashScroll()
const client = useQueryClient()
const status = useUpgradeStatus()
const releases = useUpgradeReleases()
const keys = useUpgradeKeys()

// `mixed` with a target is a run that the console recorded; `mixed` without one is only the servers running different versions (issue 91): nothing was started here, so there is nothing to clear.
const mixed = computed(
  () => status.data.value?.state === 'mixed' && !!status.data.value.targetVersion,
)
const versionsDiffer = computed(
  () => status.data.value?.state === 'mixed' && !status.data.value.targetVersion,
)
const versionList = computed(() => {
  const by = new Map<string, number>()
  for (const s of status.data.value?.servers ?? [])
    if (s.version) by.set(s.version, (by.get(s.version) ?? 0) + 1)
  return [...by].map(([v, n]) => `${v} (${n})`).join(', ')
})
// A cluster whose servers all run from the container image is upgraded by the Kubernetes operator (contract 0.48.0): the console shows the run and does not start it.
// The field that says so is `orchestrator`, not the image: a cluster of plain Docker containers runs from the image too, and nothing upgrades it (0.4.1, C11).
const allFromImage = computed(() => {
  const s = status.data.value?.servers ?? []
  return s.length > 0 && s.every((x) => x.fromImage === true)
})
const imageCluster = computed(
  () =>
    allFromImage.value &&
    (status.data.value?.servers ?? []).every((x) => x.orchestrator === 'kubernetes'),
)
/** Every server runs from the image and none is managed by Kubernetes: the console cannot upgrade it, and no operator will. */
const plainImageCluster = computed(() => allFromImage.value && !imageCluster.value)
const awaiting = computed(() => status.data.value?.awaiting)
/** A container without the upgrade service (its internal API is off): the server answers the status and nothing else, so only that and the steps are shown (issue 127). */
const statusOnly = computed(() => plainImageCluster.value && isUnsupported(releases.error.value))
// The manual replacement of a cluster of containers with no operator (issue 89): the target is the newest known release, the servers are shown in the order to replace them
// (the manager leader last) with the version each runs, so the page tracks the progress by itself.
const servers = useServers(() => plainImageCluster.value)
const targetRelease = computed(
  () => status.data.value?.available?.version ?? releases.data.value?.items[0]?.version ?? '',
)
const replaceOrder = computed(() => {
  const leaders = new Set(
    (servers.data.value?.items ?? [])
      .filter((x) => x.isManagerLeader)
      .flatMap((x) => [x.id, x.address]),
  )
  const rows = (status.data.value?.servers ?? []).map((s) => ({
    id: s.serverId,
    version: s.version,
    leader: leaders.has(s.serverId),
    done: targetRelease.value !== '' && s.version === targetRelease.value,
  }))
  return [...rows.filter((r) => !r.leader), ...rows.filter((r) => r.leader)]
})
const refresh = (): void => {
  void client.invalidateQueries({ queryKey: ['upgrade'] })
}

// --- the check for a newer release
const checking = ref(false)
const checkError = ref<unknown>(null)
async function checkNow(): Promise<void> {
  checking.value = true
  checkError.value = null
  try {
    await endpoints.checkUpgrade()
    refresh()
  } catch (e) {
    checkError.value = e
  } finally {
    checking.value = false
  }
}
const fetching = ref<string | null>(null)
// The list of releases is what the last check found, and that includes the release the servers already run: it is not
// "newer" and has nothing to fetch or to upgrade to, and neither has an older one. The versions are compared as numbers (a packaging revision such as 0.56.0-1 is the release 0.56.0);
// a release that some server does not run yet stays (a mixed cluster).
const newer = computed(() => {
  const versions = (status.data.value?.servers ?? []).map((s) => s.version)
  return (releases.data.value?.items ?? []).filter((r) => isNewerForSomeServer(r.version, versions))
})

// --- the preflight and the start
const version = ref('')
// The release the page chose by itself. The field is free text, so a version that the operator typed is left alone, but the one the page chose is replaced when it is no longer
// listed (the servers were upgraded to it), so that the checks never start with a release that the page does not offer.
let chosen = ''
watch(
  () => newer.value,
  (items) => {
    if (version.value && version.value === chosen && !items?.some((r) => r.version === chosen))
      version.value = ''
    if (!version.value && items?.length) {
      version.value = items[0]!.version
      chosen = version.value
    }
  },
  { immediate: true },
)
const preflight = ref<S['UpgradePreflight'] | null>(null)
const preflightError = ref<unknown>(null)
const preflighting = ref(false)
// The checks belong to the version they were run for: another version in the field has no checks, so the start waits for them.
let preflightFor = ''
watch(version, (v) => {
  if (preflight.value && preflightFor !== v) {
    preflight.value = null
    preflightError.value = null
  }
})
async function runPreflight(): Promise<void> {
  preflight.value = null
  preflightError.value = null
  preflighting.value = true
  const asked = version.value
  try {
    const result = (await endpoints.getUpgradePreflight(asked)) as S['UpgradePreflight']
    // The field may have changed while the checks ran: they are not shown for another version.
    if (version.value === asked) {
      preflight.value = result
      preflightFor = asked
    }
  } catch (e) {
    preflightError.value = e
  } finally {
    preflighting.value = false
  }
}
const starting = ref(false)
const confirmBackup = ref(false)
const acceptGap = ref(false)
const startBlocked = computed(() => {
  if (preflight.value === null) return 'Run the checks first.'
  if (preflight.value.startable === false) return 'A check is blocked.'
  return ''
})
/** The one reason that the start waits, said in the page (the button's own reason is a tip and a screen reader text). */
const startReason = computed(
  () => startBlocked.value || (confirmBackup.value ? '' : 'Confirm the backup.'),
)
/** Why "Run the checks" waits: a version of the form 1.2.3 is needed. */
const versionOk = computed(() => /^[0-9]+\.[0-9]+\.[0-9]+$/.test(version.value))
/** The release that the person typed, when the check found it and its files are not in the store: the checks cannot pass without them. */
const unfetched = computed(() =>
  (releases.data.value?.items ?? []).find((r) => r.version === version.value && !r.stored),
)
const retiring = ref<string | null>(null)
const startUpgrade = () =>
  endpoints.startUpgrade({
    version: version.value,
    confirm: version.value,
    confirmBackup: confirmBackup.value,
    acceptOutageGroups: (preflight.value?.groups ?? [])
      .filter((g) => g.synchronousStandby === false)
      .map((g) => g.groupId),
    acceptVisibilityGap: acceptGap.value,
  })

// --- the run
const run = useTask()
watch(
  () => status.data.value?.taskId,
  (id) => {
    if (id !== undefined && run.task.value?.id !== id) run.track(id)
  },
  { immediate: true },
)
const runError = ref<unknown>(null)
// One request of this page at a time: a second click while one is on its way is not sent.
const acting = ref(false)
async function runAction(what: 'pause' | 'resume'): Promise<void> {
  const t = run.task.value
  if (!t || acting.value) return
  runError.value = null
  acting.value = true
  try {
    if (what === 'pause') await endpoints.pauseUpgrade(t.id)
    else await endpoints.resumeUpgrade(t.id)
    run.track(t.id)
    refresh()
  } catch (e) {
    runError.value = e
  } finally {
    acting.value = false
  }
}
const cancelling = ref(false)
const cancelTyped = ref('')
const cancelError = ref<unknown>(null)
async function cancelRun(): Promise<void> {
  const t = run.task.value
  // The button, and Enter in the field of the version, come here: nothing is sent before the version is typed, or twice.
  if (!t || !status.data.value?.targetVersion || acting.value) return
  if (cancelTyped.value !== status.data.value.targetVersion) return
  cancelError.value = null
  acting.value = true
  try {
    await endpoints.cancelUpgrade(t.id, cancelTyped.value)
    cancelling.value = false
    cancelTyped.value = ''
    run.track(t.id)
    refresh()
  } catch (e) {
    cancelError.value = e
  } finally {
    acting.value = false
  }
}
// The groups that failed over during a run that was cancelled can go back to their preferred servers while the state is mixed.
const restoringPrimaries = ref(false)
// Read only while the dialog is open: which groups run their primary away from the preferred server (not known yet: the restore is not blocked).
const topology = useTopology(restoringPrimaries)
const nothingAway = computed(() => {
  const groups = topology.data.value?.groups
  return !!groups && groups.every((g) => !g.primary || g.primary.isOnPreferredServer)
})
const clearing = ref(false)
const clearError = ref<unknown>(null)
// The forced form of the contract (`force`, the target version typed, the servers left out) is the way out for servers that never return. It stays behind an
// explicit opt-in: a clear that is not forced is the check that every server runs the target.
const forceClear = ref(false)
const forceTyped = ref('')
const forceLeft = ref<string[]>([])
const forceExtra = ref('')
const forceNames = computed(() => [
  ...new Set([
    ...forceLeft.value,
    ...forceExtra.value
      .split(/[\s,]+/)
      .map((x) => x.trim())
      .filter((x) => x !== ''),
  ]),
])
const forceReady = computed(
  () =>
    !forceClear.value ||
    (forceNames.value.length > 0 &&
      forceTyped.value === (status.data.value?.targetVersion ?? '') &&
      forceTyped.value !== ''),
)
function openClear(): void {
  clearError.value = null
  forceClear.value = false
  forceTyped.value = ''
  forceLeft.value = []
  forceExtra.value = ''
  clearing.value = true
}
async function clearState(): Promise<void> {
  if (acting.value || !forceReady.value) return
  clearError.value = null
  acting.value = true
  try {
    await endpoints.declareUpgradeConsistent(
      forceClear.value ? { force: true, confirm: forceTyped.value, servers: forceNames.value } : {},
    )
    clearing.value = false
    refresh()
  } catch (e) {
    clearError.value = e
  } finally {
    acting.value = false
  }
}

// --- the keys
const keyString = ref('')
const endorsement = ref('')
const keyError = ref<unknown>(null)
async function addKey(): Promise<void> {
  if (acting.value) return
  keyError.value = null
  acting.value = true
  try {
    await endpoints.addUpgradeKey({
      key: keyString.value.trim(),
      ...(endorsement.value.trim() ? { endorsement: endorsement.value } : {}),
    })
    keyString.value = ''
    endorsement.value = ''
    void client.invalidateQueries({ queryKey: upgradeKeys.keys })
  } catch (e) {
    keyError.value = e
  } finally {
    acting.value = false
  }
}
const statusTone = (s: string): string =>
  s === 'ok' ? 'tone-ok' : s === 'warning' ? 'tone-warning' : 'tone-danger'
const statusIcon = (s: string): string => (s === 'ok' ? '✓' : s === 'warning' ? '!' : '✖')
</script>

<template>
  <PageHeader
    title="Upgrade"
    subtitle="Upgrade the servers of the cluster one at a time, from the releases of the project."
  />
  <RoleNote
    op="startUpgrade"
    what="Checking for a release, starting or stopping an upgrade and the release keys"
  />
  <QueryBoundary
    :loading="status.isPending.value"
    :error="status.error.value"
    @retry="status.refetch()"
  >
    <div v-if="status.data.value" class="stack-lg" data-testid="upgrade-page">
      <section
        v-if="versionsDiffer"
        class="banner tone-warning"
        role="status"
        aria-labelledby="up-differ-h"
        data-testid="upgrade-differ"
      >
        <h2 id="up-differ-h">The servers run different versions</h2>
        <p>
          <SafeName :value="versionList" :max="200" />. No upgrade run of the console is recorded,
          so the servers are being replaced or were replaced by hand. Until every server runs the
          same version, do not start a rebalance, a move of buckets or tables, or an operation on
          the extensions.
        </p>
      </section>

      <section
        v-if="mixed"
        class="banner tone-warning"
        role="status"
        aria-labelledby="up-mixed-h"
        data-testid="upgrade-mixed"
      >
        <h2 id="up-mixed-h">The servers run different versions</h2>
        <p>
          An upgrade to
          <strong><SafeName :value="status.data.value.targetVersion ?? ''" :max="20" /></strong>
          has started and has not ended. Until the versions agree, the operations that change the
          layout, the tables or the extensions are refused. Finish the run below, or clear the state
          after every server runs the target version.
        </p>
        <GateButton
          op="declareUpgradeConsistent"
          small
          data-testid="upgrade-clear"
          @click="openClear"
        >
          Clear the state
        </GateButton>
        <GateButton
          op="restoreUpgradePrimaries"
          small
          data-testid="upgrade-restore-primaries"
          @click="restoringPrimaries = true"
        >
          Restore the preferred primaries
        </GateButton>
      </section>

      <section aria-labelledby="up-servers-h" class="stack">
        <h2 id="up-servers-h">Servers</h2>
        <TableWrap>
          <table class="table" data-testid="upgrade-servers">
            <caption class="sr-only">
              Version, platform and upgrade helper of every server
            </caption>
            <thead>
              <tr>
                <th scope="col">Server</th>
                <th scope="col">Version</th>
                <th scope="col">Platform</th>
                <th scope="col">Helper</th>
                <th scope="col">Files verified</th>
                <th scope="col" class="num">Trusted keys</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in status.data.value.servers" :key="s.serverId">
                <th scope="row"><SafeName :value="s.serverId" :max="60" /></th>
                <td><SafeName :value="s.version" :max="30" /></td>
                <td>
                  <template v-if="s.fromImage">Container image</template>
                  <SafeName v-else :value="s.platform" :max="40" />
                </td>
                <td>
                  {{
                    s.helperPresent
                      ? s.helperVersion || 'present'
                      : s.fromImage
                        ? 'none (image)'
                        : 'missing'
                  }}
                </td>
                <td>{{ s.storeVerified ? 'yes' : 'no' }}</td>
                <td class="num">{{ s.keys?.length ?? 0 }}</td>
              </tr>
            </tbody>
          </table>
        </TableWrap>
      </section>

      <UpgradeSettingsCard v-if="!statusOnly" />
      <section v-if="!statusOnly" aria-labelledby="up-rel-h" class="stack">
        <div class="row-between">
          <h2 id="up-rel-h">Releases</h2>
          <GateButton
            op="checkUpgrade"
            small
            :disabled="checking"
            data-testid="upgrade-check"
            @click="checkNow"
          >
            Check for a newer release
          </GateButton>
        </div>
        <p class="muted">
          The check asks GitHub, which sees the address of this cluster. Nothing is installed by a
          check or a fetch.
        </p>
        <ProblemNotice v-if="checkError" :error="checkError" />
        <p class="muted" data-testid="upgrade-checked">
          <template v-if="releases.data.value?.checkedAt"
            >Last checked {{ formatDateTime(releases.data.value.checkedAt) }}.</template
          ><template v-else-if="releases.data.value">No check has run yet.</template>
        </p>
        <p v-if="!newer.length" class="muted" data-testid="upgrade-none">
          No newer release is known.
        </p>
        <ul v-else class="stack" data-testid="upgrade-releases">
          <li v-for="r in newer" :key="r.version" class="card">
            <div class="row-between">
              <strong><SafeName :value="r.version" :max="20" /></strong>
              <span class="muted"
                >{{ r.source }}, {{ r.stored ? 'files in the store' : 'files not fetched' }},
                {{ r.verified ? 'verified' : 'not verified' }}</span
              >
              <GateButton
                v-if="!plainImageCluster"
                op="fetchUpgradeRelease"
                small
                :disabled="r.stored"
                :data-testid="`upgrade-fetch-${r.version}`"
                @click="fetching = r.version"
              >
                Fetch the files
              </GateButton>
            </div>
            <ReleaseNotes v-if="r.notes" :notes="r.notes" data-testid="upgrade-notes" />
          </li>
        </ul>
      </section>

      <UpgradeUploadCard v-if="!plainImageCluster" />

      <section
        v-if="imageCluster"
        aria-labelledby="up-image-h"
        class="banner"
        role="status"
        data-testid="upgrade-image"
      >
        <h2 id="up-image-h">Managed by the Kubernetes operator</h2>
        <p>
          Every server runs from the container image, so the upgrade is not started here: change the
          version and the image digest in the KingresCluster resource and approve the staged
          revision there. The operator starts the run, and then replaces the pod of the server that
          the run waits for, one at a time, the manager leader's server last. You can pause, resume
          and cancel the run below.
        </p>
        <p v-if="awaiting" data-testid="upgrade-awaiting">
          The run waits for <strong><SafeName :value="awaiting.serverId" :max="80" /></strong> to
          run the new image.
        </p>
      </section>

      <section
        v-if="plainImageCluster"
        aria-labelledby="up-plain-h"
        class="banner"
        role="status"
        data-testid="upgrade-plain-image"
      >
        <h2 id="up-plain-h">Upgraded by replacing the container</h2>
        <p>
          Every server runs from the container image and no Kubernetes operator manages the cluster,
          so the console does not fetch, check or install an upgrade for it. Replace the containers
          yourself:
        </p>
        <ol data-testid="upgrade-manual-steps">
          <li>Make a backup that can be restored.</li>
          <li>
            Take the image digest of
            <strong v-if="targetRelease"><SafeName :value="targetRelease" :max="20" /></strong
            ><template v-else>the new release</template> from its release page (the file
            <code>kingres-image-digests</code> with its note) and check its signature.
          </li>
          <li>
            Replace the container of one server at a time with that image, on the same data volume,
            and wait until the server runs the new version below. Replace the manager leader's
            server last. A single server is stopped and started once on its volume.
          </li>
          <li>Check the alerts and this page when every server runs the new version.</li>
        </ol>
        <table class="table" data-testid="upgrade-replace-order">
          <caption>
            Order of the replacement
          </caption>
          <thead>
            <tr>
              <th scope="col">Server</th>
              <th scope="col">Runs</th>
              <th scope="col">Replaced</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in replaceOrder" :key="r.id">
              <th scope="row">
                <SafeName :value="r.id" :max="60" />
                <span v-if="r.leader" class="badge tone-info">Manager leader, last</span>
              </th>
              <td><SafeName :value="r.version" :max="30" /></td>
              <td>{{ r.done ? 'yes' : 'not yet' }}</td>
            </tr>
          </tbody>
        </table>
      </section>

      <section v-if="!allFromImage" aria-labelledby="up-pre-h" class="stack">
        <h2 id="up-pre-h">Checks and start</h2>
        <div class="row">
          <label for="up-version">Target version</label>
          <input
            id="up-version"
            v-model="version"
            type="text"
            inputmode="decimal"
            data-testid="upgrade-version"
          />
          <GateButton
            op="getUpgradePreflight"
            small
            :disabled="!versionOk || preflighting"
            data-testid="upgrade-preflight"
            @click="runPreflight"
          >
            Run the checks
          </GateButton>
        </div>
        <p v-if="!versionOk" class="muted" data-testid="upgrade-version-hint">
          Type the version as three numbers, for example 0.3.0.
        </p>
        <p
          v-if="unfetched && !plainImageCluster"
          class="notice tone-info"
          role="status"
          data-testid="upgrade-unfetched"
        >
          <span aria-hidden="true">&#9432;</span>
          <span
            >The files of {{ unfetched.version }} are not in the store yet, so the checks cannot
            pass. Fetch them here, or upload them above.
            <GateButton
              op="fetchUpgradeRelease"
              small
              data-testid="upgrade-unfetched-fetch"
              @click="fetching = unfetched.version"
              >Fetch the files</GateButton
            ></span
          >
        </p>
        <ProblemNotice v-if="preflightError" :error="preflightError" />
        <div v-if="preflight" class="stack" data-testid="upgrade-checks">
          <ul class="stack">
            <li v-for="c in preflight.checks" :key="c.id" :class="statusTone(c.status)">
              <span aria-hidden="true">{{ statusIcon(c.status) }}</span>
              <strong>{{ c.id }}</strong> {{ c.status }}: <SafeName :value="c.reason" :max="300" />
            </li>
          </ul>
          <p v-if="preflight.groups.length" class="muted">
            Expected pause of writes when a primary restarts:
            <template v-for="g in preflight.groups" :key="g.groupId"
              >group {{ g.groupId }}:
              {{
                g.expectedPauseSeconds === undefined
                  ? 'not measured'
                  : `${g.expectedPauseSeconds} s`
              }}{{ g.synchronousStandby === false ? ' (no synchronous standby: an outage)' : '' }};
            </template>
          </p>
          <p class="muted">
            While an upgrade runs, bulk inserts and copies into distributed tables are refused, and
            the ledger writes no blocks from the first restart until its update has run.
          </p>
          <p v-if="preflight.visibilityDatabases.length" class="tone-warning">
            These databases use atomic visibility and run unprotected during the upgrade:
            <SafeName :value="preflight.visibilityDatabases.join(', ')" :max="200" />.
          </p>
        </div>
        <div class="row">
          <label
            ><input v-model="confirmBackup" type="checkbox" data-testid="upgrade-backup" /> A backup
            exists and can be restored (the upgrade does not check)</label
          >
          <label v-if="preflight?.visibilityDatabases.length"
            ><input v-model="acceptGap" type="checkbox" data-testid="upgrade-gap" /> I accept the
            gap of atomic visibility</label
          >
        </div>
        <GateButton
          op="startUpgrade"
          :blocked-reason="startReason"
          data-testid="upgrade-start"
          @click="starting = true"
        >
          Start the upgrade
        </GateButton>
        <p v-if="startReason" class="muted" data-testid="upgrade-start-reason">
          The start waits: {{ startReason }}
        </p>
      </section>

      <section v-if="run.task.value" aria-labelledby="up-run-h" class="stack">
        <h2 id="up-run-h">The run</h2>
        <TaskProgress :task="run.task.value" :poll-error="run.pollError.value" />
        <p
          v-if="status.data.value?.pointOfNoReturn"
          class="notice tone-warn"
          role="status"
          data-testid="upgrade-point-of-no-return"
        >
          <span aria-hidden="true">&#9650;</span>
          <span
            >The run has passed the first extension update. Cancelling now only records a note: the
            servers that were installed stay at the new version.</span
          >
        </p>
        <ProblemNotice v-if="runError" :error="runError" />
        <div class="row">
          <GateButton
            v-if="run.task.value.state === 'running' || run.task.value.state === 'pending'"
            op="pauseUpgrade"
            small
            :disabled="acting"
            data-testid="upgrade-pause"
            @click="runAction('pause')"
          >
            Pause at the next step
          </GateButton>
          <GateButton
            v-if="run.task.value.state === 'paused'"
            op="resumeUpgrade"
            small
            :disabled="acting"
            data-testid="upgrade-resume"
            @click="runAction('resume')"
          >
            Resume
          </GateButton>
          <GateButton
            v-if="run.isActive.value || run.task.value.state === 'paused'"
            op="cancelUpgrade"
            small
            data-testid="upgrade-cancel"
            @click="cancelling = true"
          >
            Cancel the upgrade
          </GateButton>
        </div>
      </section>

      <section v-if="!statusOnly" aria-labelledby="up-keys-h" class="stack">
        <h2 id="up-keys-h">Release keys</h2>
        <QueryBoundary
          :loading="keys.isPending.value"
          :error="keys.error.value"
          @retry="keys.refetch()"
        >
          <TableWrap v-if="keys.data.value">
            <table class="table" data-testid="upgrade-keys">
              <caption class="sr-only">
                The release keys that the servers trust
              </caption>
              <thead>
                <tr>
                  <th scope="col">Fingerprint</th>
                  <th scope="col">State</th>
                  <th scope="col">Endorsed</th>
                  <th scope="col">On the servers</th>
                  <th scope="col"><span class="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="k in keys.data.value.items" :key="k.fingerprint">
                  <td>
                    <code>{{ k.fingerprint }}</code>
                  </td>
                  <td>{{ k.state }}</td>
                  <td>{{ k.endorsed ? 'yes' : 'no' }}</td>
                  <td :data-testid="`upgrade-key-servers-${k.fingerprint.slice(0, 8)}`">
                    <template v-if="k.servers?.length">
                      <span v-for="s in k.servers" :key="s.serverId" class="chip"
                        ><SafeName :value="s.serverId" kind="text" :max="40" />: {{ s.state }}</span
                      >
                    </template>
                    <template v-else>-</template>
                  </td>
                  <td>
                    <GateButton
                      v-if="k.state !== 'retired'"
                      op="retireUpgradeKey"
                      small
                      :data-testid="`upgrade-retire-${k.fingerprint.slice(0, 8)}`"
                      @click="retiring = k.fingerprint"
                    >
                      Retire
                    </GateButton>
                  </td>
                </tr>
              </tbody>
            </table>
          </TableWrap>
        </QueryBoundary>
        <p class="muted">
          A key with an endorsement of the project is added on every server. Without one it stays
          pending until root adds it on each server with
          <code>kingres-upgrade-helper keys add-local</code>; the fingerprint is then the only
          check, so compare it with the one the project publishes.
        </p>
        <label for="up-key">Key string</label>
        <input id="up-key" v-model="keyString" type="text" data-testid="upgrade-key" />
        <label for="up-end">Endorsement (optional)</label>
        <textarea id="up-end" v-model="endorsement" rows="4" data-testid="upgrade-endorsement" />
        <ProblemNotice v-if="keyError" :error="keyError" />
        <GateButton
          op="addUpgradeKey"
          small
          :disabled="keyString.trim() === '' || acting"
          data-testid="upgrade-addkey"
          @click="addKey"
        >
          Add the key
        </GateButton>
      </section>
    </div>
  </QueryBoundary>

  <TaskActionDialog
    v-if="starting"
    title="Start the upgrade"
    confirm-label="Start the upgrade"
    danger
    :type-to-confirm="version"
    :start="startUpgrade"
    :invalidate="[['upgrade']]"
    @close="starting = false"
    @done="refresh"
  >
    <p>
      The servers are upgraded one at a time, the manager leader last. Each restart pauses the
      writes of its groups for a short time. Type the version to confirm.
    </p>
  </TaskActionDialog>
  <TaskActionDialog
    v-if="fetching"
    title="Fetch the release"
    confirm-label="Fetch"
    :start="() => endpoints.fetchUpgradeRelease(fetching!)"
    :invalidate="[['upgrade']]"
    @close="fetching = null"
  >
    <p>
      The files of version {{ fetching }} are fetched into the store and every server verifies them.
      Nothing is installed.
    </p>
  </TaskActionDialog>
  <AppDialog
    v-if="cancelling"
    title="Cancel the upgrade"
    :persistent="acting"
    @close="cancelling = false"
  >
    <p>
      Servers that were installed stay at the new version and the state stays mixed. After the first
      extension update this only records a note. Type the target version to confirm.
    </p>
    <form @submit.prevent="cancelRun">
      <TypeToConfirm v-model="cancelTyped" :expected="status.data.value?.targetVersion ?? ''" />
    </form>
    <ProblemNotice v-if="cancelError" :error="cancelError" />
    <template #footer>
      <button type="button" class="btn" @click="cancelling = false">Keep going</button>
      <button
        type="button"
        class="btn btn-danger"
        :disabled="acting || cancelTyped !== (status.data.value?.targetVersion ?? '')"
        data-testid="upgrade-cancel-confirm"
        @click="cancelRun"
      >
        Cancel the upgrade
      </button>
    </template>
  </AppDialog>
  <TaskActionDialog
    v-if="restoringPrimaries"
    title="Restore the preferred primaries"
    confirm-label="Restore"
    :start="endpoints.restoreUpgradePrimaries"
    :invalidate="[['upgrade'], ['servers']]"
    :confirm-disabled="nothingAway"
    @close="restoringPrimaries = false"
    @done="refresh"
  >
    <p>
      The groups whose primary moved during the run go back to their preferred servers, one
      switchover at a time. Each switchover pauses the writes of its group for a short time.
    </p>
    <p
      v-if="nothingAway"
      class="notice tone-info"
      role="status"
      data-testid="upgrade-nothing-to-restore"
    >
      Every group already runs its primary on its preferred server: there is nothing to restore.
    </p>
  </TaskActionDialog>
  <RetireKeyDialog v-if="retiring" :fingerprint="retiring" @close="retiring = null" />
  <AppDialog v-if="clearing" title="Clear the state" :persistent="acting" @close="clearing = false">
    <p>
      The state is cleared when every server runs the target version and the final check is clean.
    </p>
    <div class="field">
      <label class="check">
        <input v-model="forceClear" type="checkbox" data-testid="upgrade-force" />
        Some servers never return: clear the state without them
      </label>
      <p class="hint muted">
        Only for a server that is unreachable or no longer a member. Every other server must run the
        target version and be healthy. The action is written to the audit log.
      </p>
    </div>
    <fieldset v-if="forceClear" class="field" data-testid="upgrade-force-box">
      <legend>Servers that are left out</legend>
      <label v-for="sv in status.data.value?.servers ?? []" :key="sv.serverId" class="check">
        <input
          v-model="forceLeft"
          type="checkbox"
          :value="sv.serverId"
          :data-testid="`upgrade-force-${sv.serverId}`"
        />
        <SafeName :value="sv.serverId" kind="name" :max="60" />
        <span class="muted">(runs {{ sv.version || 'nothing that answers' }})</span>
      </label>
      <label for="up-force-extra"
        >Servers that are no longer members (ids, separated by commas)</label
      >
      <input
        id="up-force-extra"
        v-model="forceExtra"
        class="input mono"
        autocomplete="off"
        data-testid="upgrade-force-extra"
      />
      <form @submit.prevent="clearState">
        <TypeToConfirm v-model="forceTyped" :expected="status.data.value?.targetVersion ?? ''" />
      </form>
    </fieldset>
    <ProblemNotice v-if="clearError" :error="clearError" />
    <template #footer>
      <button type="button" class="btn" @click="clearing = false">Close</button>
      <button
        type="button"
        class="btn btn-primary"
        :disabled="acting || !forceReady"
        data-testid="upgrade-clear-confirm"
        @click="clearState"
      >
        Clear the state
      </button>
    </template>
  </AppDialog>
</template>
