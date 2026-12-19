<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The Witnesses tab of the Ledger page (contract 0.51.0, design phase8-multinode-ledger.md 3.3, 5.1 and 18): the witnesses of
// the cluster with their state, the line "witnesses: N, independent: M", what witnesses run by the operator or by the project
// do and do not prove, the policy and its settings, the policy as a trust-file member, and the actions Add, Edit, Turn on or
// off and Remove. A reader sees everything; changing needs the admin role (GateButton).
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import ConfirmDialog from '@/components/ConfirmDialog.vue'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import TableWrap from '@/components/TableWrap.vue'
import EpochCard from '@/components/ledger/EpochCard.vue'
import { useResumeDialog } from '@/composables/useResumeDialog'
import WitnessDialog from '@/components/ledger/WitnessDialog.vue'
import WitnessPolicyDialog from '@/components/ledger/WitnessPolicyDialog.vue'
import WitnessSettingsDialog from '@/components/ledger/WitnessSettingsDialog.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useLedgerWitnesses } from '@/api/queries'
import { safeText } from '@/lib/safe-text'
import {
  cosignedText,
  NO_INDEPENDENT_TEXT,
  policyText,
  summaryLine,
  TRUST_DOMAIN_TEXT,
  WITNESS_INTRO_TEXT,
  witnessStatusMeta,
} from '@/lib/ledger-witness'
import type { LedgerWitness } from '@/api/types'

defineProps<{ databaseName?: string }>()
const client = useQueryClient()
const witnesses = useLedgerWitnesses()
const list = computed(() => witnesses.data.value?.items ?? [])
const summary = computed(() => witnesses.data.value?.summary)
const settings = computed(() => witnesses.data.value?.settings)

const dialog = ref<
  | { kind: 'edit'; witness: LedgerWitness | null }
  | { kind: 'remove'; witness: LedgerWitness }
  | { kind: 'settings' }
  | { kind: 'policy' }
  | null
>(null)
const notice = ref<string | null>(null)
// The way back from a step the dialog sent the person to opens it again, with what they had typed.
useResumeDialog(
  () => ['witness:new', 'witness-settings', ...list.value.map((w) => `witness:${w.id}`)],
  (key) => {
    if (key === 'witness-settings') dialog.value = { kind: 'settings' }
    else
      dialog.value = {
        kind: 'edit',
        witness: list.value.find((w) => `witness:${w.id}` === key) ?? null,
      }
  },
)

const toggle = useMutation({
  mutationFn: (v: { w: LedgerWitness; enabled: boolean }) =>
    endpoints.updateLedgerWitness(v.w.id, { enabled: v.enabled }),
  onSuccess: async (w) => {
    notice.value = `${safeText(w.name, 63)} is ${w.enabled ? 'asked' : 'not asked'} from now on.`
    await client.invalidateQueries({ queryKey: keys.ledgerWitnesses })
  },
})
const remove = useMutation({
  mutationFn: (w: LedgerWitness) => endpoints.removeLedgerWitness(w.id),
  onSuccess: async (_r, w) => {
    dialog.value = null
    notice.value = `${safeText(w.name, 63)} was removed with the cosignatures stored for it.`
    await client.invalidateQueries({ queryKey: keys.ledgerWitnesses })
  },
})
function askToggle(w: LedgerWitness): void {
  toggle.reset()
  toggle.mutate({ w, enabled: !w.enabled })
}
function closeDialog(): void {
  dialog.value = null
  remove.reset()
}
function saved(w?: LedgerWitness): void {
  notice.value = w ? `${safeText(w.name, 63)} was saved.` : 'The settings were saved.'
}
</script>

<template>
  <div class="stack-lg">
    <section class="card stack" aria-labelledby="witnesses-h" data-testid="witnesses">
      <div class="row-between">
        <h2 id="witnesses-h">Witnesses</h2>
        <GateButton
          op="addLedgerWitness"
          variant="primary"
          @click="dialog = { kind: 'edit', witness: null }"
          >Add a witness</GateButton
        >
      </div>
      <p class="muted">{{ WITNESS_INTRO_TEXT }}</p>
      <p v-if="notice" class="notice tone-ok" role="status" data-testid="witnesses-notice">
        <span aria-hidden="true">&#10003;</span><span>{{ notice }}</span>
      </p>
      <QueryBoundary
        :loading="witnesses.isPending.value"
        :error="witnesses.error.value"
        @retry="witnesses.refetch()"
      >
        <template v-if="summary && settings">
          <p class="summary-line" data-testid="witness-summary">
            <strong>{{ summaryLine(summary) }}</strong>
          </p>
          <p
            v-if="summary.independent === 0"
            class="notice tone-warn"
            role="status"
            data-testid="witness-no-independent"
          >
            <span aria-hidden="true">&#9650;</span>
            <span
              ><strong>{{ NO_INDEPENDENT_TEXT }}</strong
              >. {{ TRUST_DOMAIN_TEXT }}</span
            >
          </p>
          <p v-else class="notice tone-info" role="status" data-testid="witness-trust-domain">
            <span aria-hidden="true">&#9432;</span>
            <span
              >Independence is the statement of whoever sets it here; nothing checks it. A witness
              that is not independent of the operator of this cluster shows that the mechanism
              works, and does not protect against that operator.</span
            >
          </p>

          <div v-if="list.length === 0" class="empty" data-testid="no-witnesses">
            <strong>No witness yet</strong>
            <span class="muted"
              >Without a witness nobody else has seen the checkpoints of this ledger, and a trust
              file cannot require a cosignature.</span
            >
          </div>
          <TableWrap v-else>
            <table class="table">
              <caption class="sr-only">
                Witnesses
              </caption>
              <thead>
                <tr>
                  <th scope="col">Witness</th>
                  <th scope="col">Asked</th>
                  <th scope="col">State</th>
                  <th scope="col">Newest cosignature</th>
                  <th scope="col" class="num">Behind</th>
                  <th scope="col">Last problem</th>
                  <th scope="col"><span class="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="w in list" :key="w.id" :data-testid="`witness-${w.id}`">
                  <th scope="row">
                    <SafeName :value="w.name" kind="text" :max="63" />
                    <div class="muted">
                      <SafeName
                        :value="w.operator || 'Operator not stated'"
                        kind="text"
                        :max="120"
                      />
                    </div>
                    <div class="muted wrap mono">
                      <SafeName :value="w.submissionUrl" kind="text" :max="200" />
                    </div>
                  </th>
                  <td>
                    <span class="badge" :class="w.enabled ? 'tone-ok' : 'tone-neutral'">
                      <span aria-hidden="true">{{ w.enabled ? '✓' : '○' }}</span>
                      {{ w.enabled ? 'Asked' : 'Not asked' }}
                    </span>
                    <div class="muted" data-testid="witness-independent">
                      {{
                        w.independentOfLogOperator ? 'Stated independent' : 'Not stated independent'
                      }}
                    </div>
                  </td>
                  <td data-testid="witness-state">
                    <StatusBadge :meta="witnessStatusMeta(w.status)" />
                  </td>
                  <td data-testid="witness-cosigned">{{ cosignedText(w) }}</td>
                  <td class="num" data-testid="witness-lag">{{ w.lagSize }}</td>
                  <td data-testid="witness-problem">
                    <template v-if="w.refusal"
                      ><strong>Refused:</strong>
                      <SafeName :value="w.refusal" kind="text" :max="300"
                    /></template>
                    <SafeName v-else-if="w.lastError" :value="w.lastError" kind="text" :max="300" />
                    <span v-else class="muted">None</span>
                  </td>
                  <td>
                    <div class="row">
                      <GateButton
                        op="updateLedgerWitness"
                        small
                        :aria-label="`Edit ${safeText(w.name, 63)}`"
                        @click="dialog = { kind: 'edit', witness: w }"
                        >Edit</GateButton
                      >
                      <GateButton
                        op="updateLedgerWitness"
                        small
                        :disabled="toggle.isPending.value"
                        :aria-label="`${w.enabled ? 'Turn off' : 'Turn on'} ${safeText(w.name, 63)}`"
                        @click="askToggle(w)"
                        >{{ w.enabled ? 'Turn off' : 'Turn on' }}</GateButton
                      >
                      <GateButton
                        op="removeLedgerWitness"
                        small
                        variant="danger"
                        :aria-label="`Remove ${safeText(w.name, 63)}`"
                        @click="dialog = { kind: 'remove', witness: w }"
                        >Remove</GateButton
                      >
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </TableWrap>
          <ProblemNotice v-if="toggle.error.value" :error="toggle.error.value" />
        </template>
      </QueryBoundary>
    </section>

    <section
      class="card stack"
      aria-labelledby="witness-policy-h"
      data-testid="witness-policy-card"
    >
      <div class="row-between">
        <h2 id="witness-policy-h">Policy</h2>
        <div class="row">
          <GateButton
            op="updateLedgerWitnessSettings"
            :disabled="!settings"
            @click="dialog = { kind: 'settings' }"
            >Change the settings</GateButton
          >
          <GateButton op="getLedgerWitnessPolicy" @click="dialog = { kind: 'policy' }"
            >Policy for a trust file</GateButton
          >
        </div>
      </div>
      <template v-if="summary && settings">
        <p data-testid="witness-policy-text">{{ policyText(settings, summary) }}</p>
        <dl class="facts" data-testid="witness-settings">
          <div>
            <dt>Threshold (k)</dt>
            <dd>{{ settings.threshold }}</dd>
          </div>
          <div>
            <dt>Maximum age</dt>
            <dd>{{ settings.maxCosignatureAgeSeconds }} seconds</dd>
          </div>
          <div>
            <dt>Maximum skew</dt>
            <dd>{{ settings.maxCosignatureSkewSeconds }} seconds</dd>
          </div>
          <div>
            <dt>Colluding assumed (f)</dt>
            <dd>{{ settings.assumedColluding }}</dd>
          </div>
        </dl>
        <ul v-if="summary.warnings.length" class="plain" data-testid="witness-warnings">
          <li v-for="w in summary.warnings" :key="w" class="notice tone-warn">
            <span aria-hidden="true">&#9650;</span
            ><span><SafeName :value="w" kind="text" :max="400" /></span>
          </li>
        </ul>
        <p class="muted" data-testid="witness-statement">
          <SafeName :value="summary.statement" kind="text" :max="1000" multiline />
        </p>
      </template>
      <p v-else-if="witnesses.error.value" class="muted">
        The policy is not shown while the list cannot be read.
      </p>
      <p v-else class="muted" role="status">Loading.</p>
    </section>

    <EpochCard v-if="databaseName" :database-name="databaseName" />

    <WitnessDialog
      v-if="dialog?.kind === 'edit'"
      :key="dialog.witness?.id ?? 'new'"
      :witness="dialog.witness"
      @close="closeDialog"
      @saved="saved"
    />
    <WitnessSettingsDialog
      v-if="dialog?.kind === 'settings' && settings && summary"
      :settings="settings"
      :enabled="summary.enabled"
      @close="closeDialog"
      @saved="saved()"
    />
    <WitnessPolicyDialog v-if="dialog?.kind === 'policy'" @close="closeDialog" />
    <ConfirmDialog
      v-if="dialog?.kind === 'remove'"
      title="Remove this witness?"
      confirm-label="Remove the witness"
      danger
      :type-to-confirm="dialog.witness.name"
      :busy="remove.isPending.value"
      @cancel="closeDialog"
      @confirm="remove.mutate((dialog as { witness: LedgerWitness }).witness)"
    >
      <p>
        The witness
        <strong><SafeName :value="dialog.witness.name" kind="text" :max="63" /></strong> is no
        longer asked and the cosignatures stored for it are deleted from this cluster. Checkpoints
        that auditors already hold keep their cosignature lines. Afterwards fewer witnesses may be
        left than the threshold needs.
      </p>
      <ProblemNotice v-if="remove.error.value" :error="remove.error.value" />
    </ConfirmDialog>
  </div>
</template>

<style scoped>
.summary-line {
  margin: 0;
}
.facts {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s-4);
  margin: 0;
}
.facts dt {
  color: var(--c-text-muted);
  font-size: var(--fs-sm);
}
.facts dd {
  margin: 0;
  font-weight: 600;
}
.plain {
  list-style: none;
  margin: 0;
  padding: 0;
}
</style>
