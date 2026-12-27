<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The two ways back of a mirror of a source that is not PostgreSQL (contract 0.56.0): the acknowledgement of a driver whose digest changed
// (`confirmCdcDriver`: a mirror records the digest it was started with and its runner refuses another one until an administrator confirms it) and
// the resume after a restore of the target (`resumeCdcMirrorAfterRestore`; a PostgreSQL mirror must copy the tables again instead, 409 `restore_unsafe`).
// The console does not match the values of `stateDetail` (the contract does not list them): it shows the detail as the server gives it.
import { computed, ref } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import TaskActionDialog from '@/components/TaskActionDialog.vue'
import AppDialog from '@/components/AppDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import { kindLabel } from '@/lib/cdc'
import type { components } from '@/api/schema'

type S = components['schemas']
const props = defineProps<{
  mirror: S['CdcMirror']
  source: S['CdcSource'] | undefined
  servers: S['CdcServerList']['items']
  /** The error of the read of the servers, when it failed: an empty list then does not mean that no server has a driver. */
  serversError?: unknown
}>()

const client = useQueryClient()
const kind = computed(() => props.source?.kind)
const detail = computed(() => props.mirror.stateDetail ?? '')
// The state detail is a code that the console shows as it is and does not interpret: the contract does not list its values. A mirror that is broken
// may be one that a restore of the target stopped; the server decides (409 restore_unsafe for PostgreSQL, a failed task when the source lost the position).
const broken = computed(() => props.mirror.state === 'broken')

/** The digests of the driver of this kind, with the servers that have each: one digest is the normal case. */
const digests = computed(() => {
  const by = new Map<string, { digest: string; version: string; servers: string[] }>()
  for (const s of props.servers)
    for (const d of s.drivers ?? [])
      if (d.kind === kind.value) {
        const e = by.get(d.digest) ?? { digest: d.digest, version: d.version, servers: [] }
        e.servers.push(s.serverId)
        by.set(d.digest, e)
      }
  return [...by.values()]
})

const confirming = ref<string | null>(null)
const confirmError = ref<unknown>(null)
const confirmBusy = ref(false)
const confirmed = ref<string | null>(null)
async function confirmDriver(): Promise<void> {
  const k = kind.value
  const digest = confirming.value
  if (!k || !digest) return
  confirmError.value = null
  confirmBusy.value = true
  try {
    await endpoints.confirmCdcDriver(props.mirror.mirrorId, { kind: k, digest })
    confirmed.value = digest
    confirming.value = null
    await client.invalidateQueries({ queryKey: keys.cdcMirror(props.mirror.mirrorId) })
  } catch (e) {
    confirmError.value = e
  } finally {
    confirmBusy.value = false
  }
}
const resuming = ref(false)
</script>

<template>
  <section
    v-if="kind && kind !== 'postgres'"
    class="card stack"
    aria-labelledby="mrc-h"
    data-testid="mirror-recovery"
  >
    <h2 id="mrc-h">Driver and restore</h2>

    <h3>The driver of the connector</h3>
    <p class="muted" data-testid="mirror-driver-hint">
      A mirror records the digest of the driver it was started with. Starting or resuming it while a
      server holds another one is refused until an administrator acknowledges that digest. A changed
      driver changes what the connector does: check it, then acknowledge its digest below. Nothing
      needs acknowledging while the mirror runs with the driver it was started with.
    </p>
    <p v-if="detail" class="muted" data-testid="mirror-state-detail">
      The reason the mirror gives for its state: <code class="mono">{{ detail }}</code>.
    </p>
    <ProblemNotice v-if="serversError" :error="serversError" data-testid="mirror-servers-error" />
    <p v-else-if="digests.length === 0" class="muted" data-testid="mirror-driver-none">
      No server reports a driver for {{ kindLabel(kind) }}.
    </p>
    <ul v-else class="stack" data-testid="mirror-drivers">
      <li v-for="d in digests" :key="d.digest" class="row-between">
        <span>
          <code class="mono">{{ d.digest }}</code>
          <span class="muted"> version {{ d.version }}, on {{ d.servers.join(', ') }}</span>
          <span v-if="confirmed === d.digest" class="badge tone-ok">acknowledged</span>
        </span>
        <GateButton
          op="confirmCdcDriver"
          small
          :data-testid="`mirror-driver-confirm-${d.digest}`"
          @click="confirming = d.digest"
        >
          Acknowledge this driver
        </GateButton>
      </li>
    </ul>
    <p v-if="digests.length > 1" class="notice tone-warn" data-testid="mirror-driver-differ">
      The servers have different drivers for {{ kindLabel(kind) }}. The runner of the mirror may
      start on any of them: install the same driver everywhere before you acknowledge one.
    </p>

    <h3>After a restore of the target</h3>
    <p v-if="broken" class="notice tone-warn" role="status" data-testid="mirror-restored">
      <span aria-hidden="true">&#9650;</span> The mirror is broken (<code class="mono">{{
        detail
      }}</code
      >). If the cause was a restore of the target, the mirror can go on from the restored position
      when the source still keeps its log.
    </p>
    <p class="muted">
      Going on checks that the source still has the restored position and applies again what the
      restore removed; the mirror is then paused, and you resume it. If the source no longer has the
      position, copy the tables again (a PostgreSQL source) or start a new mirror (the other kinds).
    </p>
    <GateButton
      op="resumeCdcMirrorAfterRestore"
      small
      :blocked-reason="
        broken ? '' : 'Only a mirror that is broken, for instance after the target was restored.'
      "
      data-testid="mirror-resume-after-restore"
      @click="resuming = true"
    >
      Go on from the restored position
    </GateButton>
  </section>

  <AppDialog v-if="confirming" title="Acknowledge the driver" @close="confirming = null">
    <p>
      The mirror will accept the driver with the digest <code class="mono">{{ confirming }}</code>.
      The acknowledgement is audited with your name. Compare the digest with the one of the driver
      you installed.
    </p>
    <ProblemNotice v-if="confirmError" :error="confirmError" />
    <template #footer>
      <button type="button" class="btn" @click="confirming = null">Close</button>
      <button
        type="button"
        class="btn btn-primary"
        :disabled="confirmBusy"
        data-testid="mirror-driver-confirm-ok"
        @click="confirmDriver"
      >
        Acknowledge
      </button>
    </template>
  </AppDialog>

  <TaskActionDialog
    v-if="resuming"
    title="Go on from the restored position"
    confirm-label="Go on"
    :start="() => endpoints.resumeCdcMirrorAfterRestore(mirror.mirrorId)"
    :invalidate="[keys.cdcMirror(mirror.mirrorId), keys.cdcMirrors]"
    @close="resuming = false"
  >
    <p>
      The cluster checks that the source still has the restored position and continues from it. The
      mirror is paused afterwards; resume it when you are ready.
    </p>
  </TaskActionDialog>
</template>
