<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
<script setup lang="ts">
// The Notary tab of the Ledger page (contract 0.51.0, design phase8-multinode-ledger.md 5.2, 23 and 26): the switch of the submitter,
// the notary node this server asked, the process kingresd keeps running, and every aggregate log with its phase at the notary. A
// reader sees everything; the switch needs the admin role (GateButton). What the notary proves and does not is said first.
import { computed, ref } from 'vue'
import { useMutation, useQueryClient } from '@tanstack/vue-query'
import GateButton from '@/components/GateButton.vue'
import ProblemNotice from '@/components/ProblemNotice.vue'
import QueryBoundary from '@/components/QueryBoundary.vue'
import SafeName from '@/components/SafeName.vue'
import StatusBadge from '@/components/StatusBadge.vue'
import TableWrap from '@/components/TableWrap.vue'
import { endpoints } from '@/api/endpoints'
import { keys, useLedgerNotary } from '@/api/queries'
import { formatDateTime } from '@/lib/format'
import { saveTextFile } from '@/lib/download'
import {
  downText,
  NOTARY_INTRO_TEXT,
  NOTARY_NOT_CONFIGURED_TEXT,
  NOTARY_OFF_TEXT,
  NOTARY_TRUST_DOMAIN_TEXT,
  notaryPhaseMeta,
  recordedLine,
} from '@/lib/ledger-notary'

const client = useQueryClient()
const notary = useLedgerNotary()
const data = computed(() => notary.data.value)
const notice = ref<string | null>(null)

const toggle = useMutation({
  mutationFn: (enabled: boolean) => endpoints.updateLedgerNotarySettings({ enabled }),
  onSuccess: async (s) => {
    notice.value = s.enabled
      ? 'The manager leader submits the aggregate checkpoints to the notary from now on.'
      : 'The submission to the notary is off.'
    await client.invalidateQueries({ queryKey: keys.ledgerNotary })
  },
})

// The trust file with the member notary_policy added by the server (contract 0.51.0: `notaryPolicy`), saved as sent. The member is the operator's
// statement: the validator set is the one this cluster's notary names, so an auditor who needs protection from the operator takes the set elsewhere.
const trustWithPolicy = useMutation({
  mutationFn: () => endpoints.getLedgerTrustFile({ notaryPolicy: true }),
  onSuccess: (text) => saveTextFile('trust.json', text),
})
</script>

<template>
  <div class="stack-lg">
    <section class="card stack" aria-labelledby="notary-h" data-testid="notary">
      <div class="row-between">
        <h2 id="notary-h">Notary</h2>
        <GateButton
          v-if="data"
          op="updateLedgerNotarySettings"
          :variant="data.enabled ? undefined : 'primary'"
          :disabled="toggle.isPending.value"
          @click="toggle.mutate(!data.enabled)"
          >{{ data.enabled ? 'Turn off' : 'Turn on' }}</GateButton
        >
      </div>
      <p class="muted">{{ NOTARY_INTRO_TEXT }}</p>
      <p class="notice tone-warn" role="status" data-testid="notary-trust-domain">
        <span aria-hidden="true">&#9650;</span><span>{{ NOTARY_TRUST_DOMAIN_TEXT }}</span>
      </p>
      <p v-if="notice" class="notice tone-ok" role="status" data-testid="notary-notice">
        <span aria-hidden="true">&#10003;</span><span>{{ notice }}</span>
      </p>
      <ProblemNotice v-if="toggle.error.value" :error="toggle.error.value" />
      <QueryBoundary
        :loading="notary.isPending.value"
        :error="notary.error.value"
        @retry="notary.refetch()"
      >
        <template v-if="data">
          <p v-if="!data.enabled" class="muted" data-testid="notary-off">{{ NOTARY_OFF_TEXT }}</p>
          <p
            v-else-if="!data.configured"
            class="notice tone-warn"
            role="status"
            data-testid="notary-not-configured"
          >
            <span aria-hidden="true">&#9650;</span><span>{{ NOTARY_NOT_CONFIGURED_TEXT }}</span>
          </p>
          <template v-else>
            <dl class="facts" data-testid="notary-node">
              <div>
                <dt>Node</dt>
                <dd v-if="data.node">
                  height {{ data.node.height }}, voting power {{ data.node.votingPower
                  }}<template v-if="data.node.catchingUp"> (catching up)</template>
                </dd>
                <dd v-else>not read</dd>
              </div>
              <div v-if="data.node">
                <dt>Chain</dt>
                <dd><SafeName :value="data.node.chainId" kind="text" :max="80" /></dd>
              </div>
              <div v-if="data.nodeCheckedAt">
                <dt>Asked</dt>
                <dd>{{ formatDateTime(data.nodeCheckedAt) }}</dd>
              </div>
              <div v-if="data.supervisor">
                <dt>Process</dt>
                <dd data-testid="notary-process">
                  {{ data.supervisor.running ? 'running' : 'not running'
                  }}<template v-if="data.supervisor.held"> (stopped by an operator)</template>,
                  restarted {{ data.supervisor.restarts }} times<template
                    v-if="data.supervisor.lastExit"
                    >; last exit:
                    <SafeName :value="data.supervisor.lastExit" kind="text" :max="120"
                  /></template>
                </dd>
              </div>
            </dl>
            <p
              v-if="data.nodeError"
              class="notice tone-warn"
              role="status"
              data-testid="notary-node-error"
            >
              <span aria-hidden="true">&#9650;</span
              ><span
                >The notary node is not fine<template v-if="data.downSeconds > 0">
                  (for {{ downText(data.downSeconds) }})</template
                >: <SafeName :value="data.nodeError" kind="text" :max="300" />. New checkpoints are
                not recorded until it is; the ledger keeps building.</span
              >
            </p>
            <p class="summary-line" data-testid="notary-summary">
              <strong>{{ recordedLine(data) }}</strong>
            </p>
            <div class="stack" data-testid="notary-trust-file">
              <div class="row">
                <button
                  type="button"
                  class="btn btn-small"
                  :disabled="trustWithPolicy.isPending.value"
                  @click="trustWithPolicy.mutate()"
                >
                  Download the trust file with the notary policy
                </button>
              </div>
              <p class="muted">
                The file pins the validator set that this cluster's own notary names. It is the
                operator's statement, not a source of first trust: an auditor who needs protection
                from the operator takes the validator set from a channel of his own.
              </p>
              <ProblemNotice
                v-if="trustWithPolicy.error.value"
                :error="trustWithPolicy.error.value"
              />
              <p
                v-if="trustWithPolicy.isSuccess.value"
                class="muted"
                role="status"
                data-testid="notary-trust-saved"
              >
                The trust file with the notary policy was saved as trust.json.
              </p>
            </div>
            <div v-if="data.logs.length === 0" class="empty" data-testid="notary-no-logs">
              <strong>No aggregate log yet</strong>
              <span class="muted">A log is submitted once it has a signed checkpoint.</span>
            </div>
            <TableWrap v-else>
              <table class="table">
                <caption class="sr-only">
                  Aggregate logs at the notary
                </caption>
                <thead>
                  <tr>
                    <th scope="col">Database</th>
                    <th scope="col">State</th>
                    <th scope="col">Size here</th>
                    <th scope="col">Size at the notary</th>
                    <th scope="col">Proof</th>
                    <th scope="col">Last submitted</th>
                  </tr>
                </thead>
                <tbody>
                  <tr v-for="l in data.logs" :key="l.origin" data-testid="notary-log">
                    <td><SafeName :value="l.database" kind="text" :max="63" /></td>
                    <td>
                      <StatusBadge :meta="notaryPhaseMeta(l.phase)" />
                      <p v-if="l.lastError" class="muted small">
                        <SafeName :value="l.lastError" kind="text" :max="300" />
                      </p>
                    </td>
                    <td>{{ l.size }}</td>
                    <td>{{ l.registeredSize }}</td>
                    <td>
                      <template v-if="l.proofSize > 0"
                        >size {{ l.proofSize
                        }}<template v-if="l.proofAt">
                          , {{ formatDateTime(l.proofAt) }}</template
                        ></template
                      ><template v-else>none yet</template>
                    </td>
                    <td>{{ l.lastSubmitAt ? formatDateTime(l.lastSubmitAt) : 'never' }}</td>
                  </tr>
                </tbody>
              </table>
            </TableWrap>
          </template>
        </template>
      </QueryBoundary>
    </section>
  </div>
</template>
