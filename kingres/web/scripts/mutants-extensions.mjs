// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Mutants of the extension console (phase 15). Each mutant changes one rule of the lock, plan and switch logic in the source, runs the
// tests that guard it, and must make them FAIL ("killed"). A mutant that leaves the tests green ("survived") is a gap in the tests.
// The file is restored after every run, also when the run is interrupted.
//
//   node scripts/mutants-extensions.mjs            all mutants
//   node scripts/mutants-extensions.mjs lib        only the group whose name starts with "lib"
//
// The mock mutants run the mock tests, the library mutants the rules tests, the page mutants the page tests (the slowest).
import { spawnSync } from 'node:child_process'
import { readFileSync, writeFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = join(dirname(fileURLToPath(import.meta.url)), '..')
const LIB = 'src/lib/extensions.ts'
const MOCK = 'src/mocks/extensions.ts'
const TESTS = {
  lib: ['tests/extensions-lib-0-30.test.ts'],
  mock: ['tests/extensions-mock-0-30.test.ts'],
  page: ['tests/extensions-ui-0-30.test.ts'],
}

/** [group, name, file, text to find (the first occurrence), replacement] */
const MUTANTS = [
  ['lib', 'a feature in use counts as locked', LIB, "f.state !== 'locked'", "f.state === 'free'"],
  ['lib', 'a locked feature without an extension still locks', LIB, ' || !f.lockedBy', ''],
  [
    'lib',
    'Distribute is locked by moves, not sharding',
    LIB,
    "distributeTable: 'sharding'",
    "distributeTable: 'moves'",
  ],
  [
    'lib',
    'time partitions are locked by columnar',
    LIB,
    "putPartitionPolicy: 'timepart'",
    "putPartitionPolicy: 'columnar'",
  ],
  [
    'lib',
    'the ledger action ignores the ledger lock',
    LIB,
    "enableTableLedger: 'ledger'",
    "enableTableLedger: 'sketch'",
  ],
  [
    'lib',
    'the lock text does not name the extension',
    LIB,
    'Locked by ${lock.extension} in this database.',
    'Locked in this database.',
  ],
  [
    'lib',
    'the lock text drops the way out',
    LIB,
    ' Switch ${lock.extension} off in the Extensions tab to use it again.',
    '',
  ],
  [
    'lib',
    'turning off uses canTurnOn (dependents ignored)',
    LIB,
    'const allowed = on ? entry.switch.canTurnOff : entry.switch.canTurnOn',
    'const allowed = entry.switch.canTurnOn || entry.switch.canTurnOff',
  ],
  [
    'lib',
    'a refused entry can be switched',
    LIB,
    'const disabled = (refused || !allowed) && !libraryStep',
    'const disabled = !allowed && !libraryStep',
  ],
  [
    'lib',
    'any blocker with a library blocker opens the library step',
    LIB,
    ".every((b) => b.code === 'libraryNotPreloaded')",
    ".some((b) => b.code === 'libraryNotPreloaded')",
  ],
  [
    'lib',
    'a disabled switch without a blocker has no reason',
    LIB,
    'if (disabled && blockers.length === 0) {',
    'if (false) {',
  ],
  [
    'lib',
    'turning off needs no confirmation',
    LIB,
    "if (plan.state === 'off') return true",
    'if (false) return true',
  ],
  [
    'lib',
    'locks need no confirmation',
    LIB,
    'if (plan.locksApplied.length > 0) return true',
    'if (false) return true',
  ],
  [
    'lib',
    'an empty restart plan needs a confirmation',
    LIB,
    'restart.steps.length > 0',
    'restart.steps.length >= 0',
  ],
  [
    'lib',
    'a restart plan needs no confirmation',
    LIB,
    "return restart !== null && restart.direction !== 'none' && restart.steps.length > 0",
    'return false',
  ],
  [
    'lib',
    'adding: primaries before standbys',
    LIB,
    "s.role === 'standby' ? 0 : 1, s.shardGroupId]",
    "s.role === 'standby' ? 1 : 0, s.shardGroupId]",
  ],
  [
    'lib',
    'adding: the map group first',
    LIB,
    's.shardGroupId === 0 ? 1 : 0',
    's.shardGroupId === 0 ? 0 : 1',
  ],
  [
    'lib',
    'removing: standbys first',
    LIB,
    "s.role === 'primary' ? 0 : 1, s.shardGroupId === 0",
    "s.role === 'primary' ? 1 : 0, s.shardGroupId === 0",
  ],
  [
    'lib',
    'the direction none restarts everything',
    LIB,
    "if (!plan || plan.direction === 'none') return []",
    'if (!plan) return []',
  ],
  [
    'lib',
    'outages are the safe steps',
    LIB,
    '.filter((s) => s.outage)',
    '.filter((s) => !s.outage)',
  ],
  [
    'lib',
    'missing no longer wins over a changed digest',
    LIB,
    "['missing', 'mismatch', 'unknown']",
    "['mismatch', 'missing', 'unknown']",
  ],
  [
    'lib',
    'an unknown state is verified',
    LIB,
    "['missing', 'mismatch', 'unknown']",
    "['missing', 'mismatch']",
  ],
  [
    'lib',
    'files that need no check count as a match',
    LIB,
    "return states.every((s) => s === 'notApplicable') ? 'notApplicable' : 'match'",
    "return 'notApplicable'",
  ],
  [
    'lib',
    'nothing checked is verified',
    LIB,
    "if (states.length === 0) return 'unknown'",
    "if (states.length === 0) return 'match'",
  ],
  [
    'lib',
    'a newer version is marked on every extension',
    LIB,
    'entry.installed && entry.targetVersion !== null',
    'entry.targetVersion !== null',
  ],
  ['lib', 'a changed package is not lacking', LIB, " || s.digestState === 'mismatch'", ''],
  ['lib', 'the entry digest is guessed', LIB, 'return entry.digestState', "return 'match'"],
  [
    'lib',
    'an alert of another kind is counted',
    LIB,
    '(EXTENSION_ALERT_KINDS as readonly string[]).includes(a.kind)',
    'true',
  ],
  [
    'lib',
    'an unknown feature is offered',
    LIB,
    'return lockText(featureLock(set, FEATURE_OF_ACTION[action])) || actionUnknownText(set, action)',
    'return lockText(featureLock(set, FEATURE_OF_ACTION[action]))',
  ],
  [
    'lib',
    'a free feature counts as unknown',
    LIB,
    "return featureUnknown(set, feature) ? unknownText(feature) : ''",
    'return unknownText(feature)',
  ],
  ['lib', 'an unknown state is not recognised', LIB, "?.state === 'unknown'", "?.state === 'free'"],
  ['lib', 'notChecked is not recognised', LIB, "b.code === 'notChecked'", "b.code === 'noCheck'"],

  [
    'mock',
    'a locked feature does not refuse (KE007)',
    MOCK,
    "if (!lock) return\n  throw problem(\n    'feature_locked'",
    "if (true) return\n  throw problem(\n    'feature_locked'",
  ],
  [
    'mock',
    'the way back to rows is refused too',
    MOCK,
    "setTableStorage: ['columnar', (b) => b.accessMethod === 'columnar']",
    "setTableStorage: ['columnar']",
  ],
  ['mock', 'an extension locks no feature', MOCK, 'if (e?.locks.includes(f))', 'if (false)'],
  [
    'mock',
    'dependents do not stop the switch-off plan',
    MOCK,
    'if (deps.length > 0)\n      out.push(',
    'if (deps.length > 99)\n      out.push(',
  ],
  [
    'mock',
    'dependents are dropped with a cascade',
    MOCK,
    "if (deps.length > 0)\n    throw problem(\n      'extension_has_dependents'",
    "if (deps.length > 99)\n    throw problem(\n      'extension_has_dependents'",
  ],
  [
    'mock',
    'a feature in use does not block the switch-on',
    MOCK,
    'if (used.length > 0) {\n      const [one, many]',
    'if (used.length > 99) {\n      const [one, many]',
  ],
  [
    'mock',
    'needsFree is ignored',
    MOCK,
    'for (const f of e.needsFree) {',
    'for (const f of [] as typeof e.needsFree) {',
  ],
  [
    'mock',
    'a refused extension can be installed',
    MOCK,
    "if (e.status === 'refused')\n    return [",
    'if (false)\n    return [',
  ],
  [
    'mock',
    'a restart without the downtime acknowledgement is accepted',
    MOCK,
    'if (b.restart && b.acknowledgeDowntime !== true)',
    'if (false)',
  ],
  [
    'mock',
    'a library of an installed extension can be removed',
    MOCK,
    'if (users.length > 0)',
    'if (users.length > 99)',
  ],
  [
    'mock',
    'a library that is not loaded does not block',
    MOCK,
    'if (notLoaded.length > 0)',
    'if (notLoaded.length > 99)',
  ],
  [
    'mock',
    'a change that adds and removes is not blocked',
    MOCK,
    'if (mixed)\n    blockers.push(',
    'if (false)\n    blockers.push(',
  ],
  [
    'mock',
    'a library an extension needs is not a blocker of the preload plan',
    MOCK,
    '  for (const lib of removed) {\n    const users = Object.entries(x.installed).flatMap(([db, list]) =>\n      Object.keys(list)\n        .filter((n) => regEntry(n)?.preloadLibraries.includes(lib))\n        .map((n) => `${db}/${n}`),\n    )\n    if (users.length > 0)\n      blockers.push(',
    '  for (const lib of removed) {\n    const users = Object.entries(x.installed).flatMap(([db, list]) =>\n      Object.keys(list)\n        .filter((n) => regEntry(n)?.preloadLibraries.includes(lib))\n        .map((n) => `${db}/${n}`),\n    )\n    if (users.length > 99)\n      blockers.push(',
  ],
  [
    'mock',
    'a restart plan is given although the library is loaded',
    MOCK,
    "state === 'on' && blockers.some((b) => b.code === 'libraryNotPreloaded')",
    "state === 'on' && true",
  ],
  [
    'mock',
    'an unknown feature is reported as free',
    MOCK,
    "state: 'unknown',\n          known: false,",
    "state: 'free',\n          known: false,",
  ],
  [
    'mock',
    'a feature operation is allowed while the use is unknown',
    MOCK,
    'if (!lock && extensionsOf(s).knobs.unknownFeatures.has(f))\n    throw',
    'if (false)\n    throw',
  ],
  [
    'mock',
    'an unknown feature does not block a switch',
    MOCK,
    'if (x.knobs.unknownFeatures.has(f)) {',
    'if (false) {',
  ],

  [
    'page',
    'Distribute table ignores the lock',
    'src/pages/DatabaseDetailPage.vue',
    "? featureLocks.reason('distributeTable')",
    "? ''",
  ],
  [
    'page',
    'Time partitioning ignores the lock',
    'src/pages/DatabaseDetailPage.vue',
    ':blocked-reason="featureLocks.reason(\'putPartitionPolicy\')"',
    ':blocked-reason="\'\'"',
  ],
  [
    'page',
    'Convert storage ignores the lock',
    'src/pages/DatabaseDetailPage.vue',
    "(storageKind(t) === 'columnar'\n                              ? ''\n                              : featureLocks.reason('setTableStorage'))",
    "''",
  ],
  [
    'page',
    'Enable ledger is locked by the wrong feature',
    'src/pages/DatabaseDetailPage.vue',
    "featureLocks.reason('enableTableLedger')",
    "featureLocks.reason('setTableStorage')",
  ],
  [
    'page',
    'the table page ignores the lock',
    'src/pages/TableDetailPage.vue',
    "return storageKind({ storage: t.value?.storage }) === 'columnar'\n    ? ''\n    : featureLocks.reason('setTableStorage')",
    "return ''",
  ],
  [
    'page',
    'a disabled switch can be clicked',
    'src/components/extensions/ExtensionSwitch.vue',
    '@click="disabled ? undefined : emit(\'toggle\')"',
    '@click="emit(\'toggle\')"',
  ],
  [
    'page',
    'a plan that needs a confirmation is applied at once',
    'src/components/extensions/DatabaseExtensionsTab.vue',
    'if (!p.allowed || needsConfirmation(p)) plan.value = p',
    'if (!p.allowed) plan.value = p',
  ],
  [
    'page',
    'a blocked plan can be applied',
    'src/components/extensions/DatabaseExtensionsTab.vue',
    'if (!p.allowed || needsConfirmation(p)) plan.value = p',
    'if (needsConfirmation(p)) plan.value = p',
  ],
  [
    'page',
    'an outage needs no acknowledgement',
    'src/components/extensions/PreloadChangeDialog.vue',
    ':confirm-disabled="!plan.allowed || (outage && !ack)"',
    ':confirm-disabled="!plan.allowed"',
  ],
  [
    'page',
    'the reasons of a disabled switch are hidden',
    'src/components/extensions/DatabaseExtensionsTab.vue',
    'v-if="switchView(e).disabled || switchView(e).libraryStep"\n                    :id="reasonId(e)"',
    'v-if="false"\n                    :id="reasonId(e)"',
  ],
  [
    'page',
    'the library step is not offered',
    'src/components/extensions/ExtensionSwitchDialog.vue',
    'v-if="libraryOnly"\n        type="button"',
    'v-if="false"\n        type="button"',
  ],
  [
    'page',
    'the restart order is the order of the server',
    'src/components/extensions/RestartPlanView.vue',
    'const steps = computed(() => orderRestartSteps(props.plan))',
    'const steps = computed(() => props.plan?.steps ?? [])',
  ],
  [
    'page',
    'a blocked preload change can be confirmed',
    'src/components/extensions/PreloadChangeDialog.vue',
    ':confirm-disabled="!plan.allowed || (outage && !ack)"',
    ':confirm-disabled="outage && !ack"',
  ],
  [
    'page',
    'the history does not link to the task',
    'src/components/extensions/ExtensionHistoryTab.vue',
    'v-if="e.taskId !== null && e.taskId !== undefined"',
    'v-if="false"',
  ],
  [
    'page',
    'the dashboard card counts nothing',
    'src/components/extensions/ExtensionsSummaryCard.vue',
    'const total = computed(() => EXTENSION_ALERT_KINDS.reduce((n, k) => n + counts.value[k], 0))',
    'const total = computed(() => 0)',
  ],
  [
    'page',
    'an unknown use leaves Convert storage open on a columnar table',
    'src/pages/DatabaseDetailPage.vue',
    "? featureLocks.unknownReason('setTableStorage')",
    "? ''",
  ],
]

const only = process.argv[2]
const nameFilter = process.argv[3]
const results = []
let current = null
const restore = () => {
  if (current) writeFileSync(current.path, current.text)
  current = null
}
process.on('SIGINT', () => {
  restore()
  process.exit(130)
})

for (const [group, name, file, from, to] of MUTANTS) {
  if (only && !group.startsWith(only)) continue
  if (nameFilter && !name.includes(nameFilter)) continue
  const path = join(root, file)
  const text = readFileSync(path, 'utf8')
  if (!text.includes(from)) {
    results.push({ group, name, outcome: 'NOT APPLIED (the text to change is gone)' })
    continue
  }
  current = { path, text }
  writeFileSync(
    path,
    text.replace(from, () => to),
  )
  const run = spawnSync(
    process.execPath,
    [
      join(root, 'node_modules/vitest/vitest.mjs'),
      'run',
      ...TESTS[group],
      '--bail=1',
      '--maxWorkers=1',
    ],
    { cwd: root, encoding: 'utf8', timeout: 900_000 },
  )
  restore()
  results.push({ group, name, outcome: run.status === 0 ? 'SURVIVED' : 'killed' })
  console.log(`${results[results.length - 1].outcome.padEnd(9)} [${group}] ${name}`)
}

const bad = results.filter((r) => r.outcome !== 'killed')
console.log(`\n${results.length - bad.length} of ${results.length} mutants killed.`)
for (const r of bad) console.log(`  ${r.outcome}: [${r.group}] ${r.name}`)
process.exit(bad.length === 0 ? 0 : 1)
