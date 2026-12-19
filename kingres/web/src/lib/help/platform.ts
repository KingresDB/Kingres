// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Help for the pages of the platform area: Settings, Extensions, Upgrade and Configuration.
import type { HelpMap } from './types'

const help: HelpMap = {
  settings: {
    purpose: [
      'Cluster-wide settings: how many standby copies a shard group gets, automatic failover, how many shards move at once, which features are on, and the switches that allow data transfer, mirroring and clone or snapshots.',
      'Many buttons on other pages are disabled until the matching switch here is on. When that happens, the page tells you which section to open.',
    ],
    before: [
      'Reading needs the role kingres_readonly. Saving a change needs kingres_admin; with a lower role the Save buttons are disabled and say which role is needed.',
      'Turning on Sharding or Ledger for the first time needs a restart of every server. The page shows a warning with the servers to restart.',
    ],
    tasks: [
      {
        title: 'Set the default replicas and durability',
        steps: [
          'In the Replication section, set "Default replica count" (0 to 3).',
          'Pick "Default durability for new databases".',
          'Select "Save settings". A new replica count starts a task that adds or removes standbys; follow it on the Tasks page.',
        ],
        links: [
          {
            label: 'Open Settings: Replication',
            to: { name: 'settings', hash: '#settings-replication' },
          },
        ],
      },
      {
        title: 'Configure automatic failover',
        steps: [
          'In the Auto-failover section, tick "Fail over automatically when a server stops answering".',
          'Set "Timeout (seconds)" and "Maximum automatic failovers".',
          'Check the list "Automatic failover needs:" under the fields, then select "Save settings".',
        ],
        links: [
          {
            label: 'Open Settings: Auto-failover',
            to: { name: 'settings', hash: '#settings-auto-failover' },
          },
          { label: 'Open Replication', to: { name: 'replication' } },
        ],
      },
      {
        title: 'Change how many shard moves run at once',
        steps: [
          'In the Rebalance section, set "Concurrent moves" (1 to 64).',
          'Select "Save settings". The Rebalance page uses this value.',
        ],
        links: [
          {
            label: 'Open Settings: Rebalance',
            to: { name: 'settings', hash: '#settings-rebalance' },
          },
          { label: 'Open Rebalance', to: { name: 'rebalance' } },
        ],
      },
      {
        title: 'Turn on Sharding or Ledger',
        steps: [
          'In the Features section, tick "Sharding" or "Ledger".',
          'Select "Save settings" and confirm.',
          'Restart every server listed in the warning at the top of the page (each server page has the restart action).',
        ],
        links: [
          {
            label: 'Open Settings: Features',
            to: { name: 'settings', hash: '#settings-features' },
          },
        ],
      },
      {
        title: 'Allow table export and import (CSV)',
        steps: [
          'In the Data transfer section, tick "Allow table export and import (CSV files)".',
          'Adjust "Retention (hours)", "Largest file (GiB)", "Staging quota (GiB)" and "Transfers at once" if the defaults do not fit.',
          'Select "Save settings". The Export CSV and Import CSV actions on a table page work only after this, and only over HTTPS.',
        ],
        links: [
          {
            label: 'Open Settings: Data transfer',
            to: { name: 'settings', hash: '#settings-data-transfer' },
          },
        ],
      },
      {
        title: 'Allow clone and snapshots',
        steps: [
          'Find the card "Clone and snapshots".',
          'Tick the switch of the group you need: "Clone of a database", "Snapshots of a database" or "Snapshots of a table".',
          'Set its limits and save with the button of that card.',
        ],
        links: [
          {
            label: 'Open Settings: Clone and snapshots',
            to: { name: 'settings', hash: '#settings-clone-snapshot' },
          },
        ],
      },
      {
        title: 'Allow live transfer or mirroring',
        steps: [
          'For a live transfer to another PostgreSQL server, find the card "Live transfer of a database" and tick "Allow the live transfer of databases".',
          'For mirrors of other databases, find the card "Mirroring" and tick "Allow the mirroring of databases".',
          'Save with the button of that card. "Pause every transfer ..." and "Pause every mirror ..." stop the work at a transaction boundary without losing the position.',
        ],
        links: [
          {
            label: 'Open Settings: Live transfer',
            to: { name: 'settings', hash: '#settings-live-transfer' },
          },
          { label: 'Open Settings: Mirroring', to: { name: 'settings', hash: '#settings-cdc' } },
          { label: 'Open Mirrors', to: { name: 'mirrors' } },
        ],
      },
      {
        title: 'Set up ledger anchoring',
        steps: [
          'Find the card "Ledger anchoring".',
          'Set "Anchor every (seconds)" and "Targets that must have anchored".',
          'Tick "Anchoring is required" if a missing anchor should raise a warning instead of a notice.',
          'Select "Save anchoring settings". The targets themselves are added on the Ledger page.',
        ],
        links: [
          {
            label: 'Open Settings: Ledger anchoring',
            to: { name: 'settings', hash: '#settings-anchor' },
          },
          { label: 'Open Ledger: Anchoring', to: { name: 'ledger', query: { tab: 'anchoring' } } },
        ],
      },
    ],
    terms: [
      {
        term: 'Replica count',
        meaning: 'How many standby copies each shard group keeps besides its primary.',
      },
      {
        term: 'Durability',
        meaning:
          'Whether a commit waits for a standby (synchronous) or not; the default given to new databases.',
      },
      {
        term: 'Auto-failover',
        meaning:
          'The cluster promotes a standby by itself when a server has been silent for the timeout.',
      },
      {
        term: 'Staging quota',
        meaning: 'The disk room all staged CSV files together may use on the manager leader.',
      },
      {
        term: 'Mirror',
        meaning: 'A database kept in step with a database of another system (change data capture).',
      },
    ],
    learnMore: [
      { label: 'Settings of kingresd (reference)', file: 'settings.md' },
      { label: 'Operator guide', file: 'operator-guide.md' },
      { label: 'Live transfer', file: 'live-transfer.md' },
      { label: 'Mirrors', file: 'mirrors.md' },
    ],
  },

  extensions: {
    purpose: [
      'The registry of the extensions KingresDB bundles and tests, the libraries that every server loads at start, and the history of changes to them.',
      'The switches that turn an extension on in one database are not here: they are in the Extensions tab of that database.',
    ],
    before: [
      'Reading needs kingres_readonly. Changing the preload list needs kingres_admin.',
      'A change to the preload list needs a restart of the servers; the page shows the restart plan before anything happens.',
    ],
    defaultTab: 'catalogue',
    tasks: [
      {
        title: 'Turn an extension on in a database',
        steps: [
          'Open the database from the Databases page.',
          'Open its Extensions tab and switch the extension on there.',
        ],
        links: [{ label: 'Open Databases', to: { name: 'databases' } }],
      },
    ],
    terms: [
      {
        term: 'Preload library',
        meaning:
          'A library PostgreSQL loads at server start (shared_preload_libraries); it needs a restart to change.',
      },
      {
        term: 'Registry',
        meaning:
          'The list of bundled, tested extensions with their versions and whether they work with sharded tables.',
      },
    ],
    learnMore: [
      {
        label: 'Extensions in the operator guide',
        file: 'operator-guide.md',
        anchor: '15-extensions',
      },
    ],
    tabs: {
      catalogue: {
        title: 'Catalogue',
        purpose:
          'Every extension of the registry with its status, versions per PostgreSQL major and whether its files are on every server.',
        tasks: [
          {
            title: 'Find an extension',
            steps: [
              'Type in "Search" to filter by name.',
              'Use "Status" to show only Supported, Local tables only or Refused extensions.',
              'Select the details button on a row for its classes, placement and compatibility.',
            ],
          },
        ],
        terms: [
          { term: 'Supported', meaning: 'Works with sharded tables and with local tables.' },
          { term: 'Local tables only', meaning: 'Works, but not on sharded tables.' },
          { term: 'Refused', meaning: 'Not bundled; KingresDB does not offer it.' },
        ],
      },
      preload: {
        title: 'Preload',
        purpose:
          'The libraries loaded at server start, in the order the registry gives them, and what each server runs now.',
        before: [
          'kingres_admin is needed to add or remove a library. Servers must be restarted afterwards.',
        ],
        tasks: [
          {
            title: 'Add a library',
            steps: [
              'In "Add a library", find the library in the table.',
              'Select "Add (restart needed)" and read the restart plan.',
              'Confirm, then restart the servers that show "Pending restart" in the Servers table.',
            ],
          },
          {
            title: 'Check the files on every server',
            steps: [
              'Under "Preload libraries", select "Check on every server".',
              'Confirm with "Check".',
            ],
          },
        ],
      },
      history: {
        title: 'History',
        purpose:
          'Who changed the extension setup, when, and the result. A task link opens the task that did the work.',
        tasks: [
          {
            title: 'Read older changes',
            steps: ['Scroll to the end of the table and select "Load older events".'],
            links: [{ label: 'Open Tasks', to: { name: 'tasks' } }],
          },
        ],
      },
    },
  },

  upgrade: {
    purpose: [
      'Upgrades the servers of the cluster one at a time to a newer KingresDB release, from the console. It shows what each server runs, finds newer releases, runs the checks, starts the upgrade and shows its progress.',
      'Clusters that run from container images are not upgraded here; the page then explains what to do instead.',
    ],
    before: [
      'Reading needs kingres_readonly. Checking, fetching, starting, pausing, cancelling and managing keys need kingres_admin.',
      'Make a backup that can be restored first: the start asks you to confirm it.',
      'The release files must be on the servers: fetch them from GitHub, or upload them if the cluster cannot reach GitHub.',
    ],
    tasks: [
      {
        title: 'Find and fetch a newer release',
        steps: [
          'In "Releases", select "Check for a newer release".',
          'Read the release notes under the release.',
          'Select "Fetch the files" and confirm with "Fetch".',
        ],
        links: [{ label: 'Open Upgrade: Releases', to: { name: 'upgrade', hash: '#up-rel-h' } }],
      },
      {
        title: 'Upload the files when GitHub is not reachable',
        steps: [
          'In "Upload the files of a release", choose the files with "Files of the release".',
          'Start the upload and wait until every file shows full progress. "Cancel the upload" stops it.',
        ],
        links: [{ label: 'Open Upgrade: Upload', to: { name: 'upgrade', hash: '#up-upload-h' } }],
      },
      {
        title: 'Run the checks and start the upgrade',
        steps: [
          'In "Checks and start", type the version in "Target version".',
          'Select "Run the checks" and read every result.',
          'Tick the backup confirmation (and, if shown, the acceptance of the gap in atomic visibility).',
          'Select "Start the upgrade" and confirm.',
        ],
        links: [
          { label: 'Open Upgrade: Checks and start', to: { name: 'upgrade', hash: '#up-pre-h' } },
        ],
      },
      {
        title: 'Follow, pause or cancel a run',
        steps: [
          'In "The run", watch the progress of each server.',
          'Select "Pause at the next step" to stop after the current step, then "Resume" to continue.',
          'Select "Cancel the upgrade" to stop it; the confirmation has "Keep going" to go back.',
        ],
        links: [
          { label: 'Open Upgrade: The run', to: { name: 'upgrade', hash: '#up-run-h' } },
          { label: 'Open Tasks', to: { name: 'tasks' } },
        ],
      },
      {
        title: 'Check for releases automatically',
        steps: [
          'In "Check for a newer release", tick the automatic check and set "Days between two checks".',
          'Select "Save".',
        ],
        links: [
          { label: 'Open Upgrade: automatic check', to: { name: 'upgrade', hash: '#up-set-h' } },
        ],
      },
      {
        title: 'Add or retire a release key',
        steps: [
          'In "Release keys", paste the key in "Key string" and, if you have one, the "Endorsement (optional)".',
          'Select "Add the key". To stop trusting a key, select "Retire" on its row.',
        ],
        links: [
          { label: 'Open Upgrade: Release keys', to: { name: 'upgrade', hash: '#up-keys-h' } },
        ],
      },
    ],
    terms: [
      {
        term: 'Preflight',
        meaning:
          'The checks run before an upgrade: versions, files, backup, pause expected for every group.',
      },
      {
        term: 'Mixed versions',
        meaning:
          'Servers run different versions, for example in the middle of a run. If a run was recorded, "Clear the state" or "Restore the preferred primaries" finish it.',
      },
      {
        term: 'Release key',
        meaning: 'The signing key the servers trust to verify the files of a release.',
      },
    ],
    learnMore: [
      { label: 'Upgrade guide', file: 'upgrade.md' },
      {
        label: 'The rolling upgrade from the console',
        file: 'upgrade.md',
        anchor: 'the-rolling-upgrade-from-the-console-and-kingres-cli',
      },
    ],
  },

  configuration: {
    purpose: [
      'The PostgreSQL settings of every server at four levels (cluster, server group, server and database), the history of changes with revert, and the clocks and time zones.',
      'A change never restarts anything. What needs a restart is listed, and you restart it as a decision of its own.',
    ],
    before: [
      'Everyone who may read the cluster sees the values. Changing a setting, reverting a change and restarting need kingres_admin.',
      'If a server is down, the change waits and is applied when it is back; a failed change is shown in red at the top.',
    ],
    defaultTab: 'parameters',
    tasks: [
      {
        title: 'Restart the instances that wait for it',
        steps: [
          'When the warning says servers wait for a restart, select "Restart pending instances" at the top right.',
          'Read the restart order and confirm.',
        ],
      },
    ],
    terms: [
      {
        term: 'Level',
        meaning:
          'Where a value is set: the cluster, a server group, one server or one database. A narrower level overrides a wider one.',
      },
      {
        term: 'Override',
        meaning:
          'A value set at a level instead of the default. "Remove this override" returns to the wider level.',
      },
      {
        term: 'Pending restart',
        meaning:
          'The value is saved but the running server still uses the old one until it restarts.',
      },
    ],
    learnMore: [
      {
        label: 'Configuration and time',
        file: 'operator-guide.md',
        anchor: '9-configuration-and-time',
      },
    ],
    tabs: {
      parameters: {
        title: 'Parameters',
        purpose: 'Every parameter with its value on each server, its default and its range.',
        tasks: [
          {
            title: 'Change a parameter',
            steps: [
              'Filter with "Name or description" or "Category".',
              'Select "Edit" on the row.',
              'Choose the "Level", the scope and the "Value".',
              'Read the "Effect of the change on every server" preview, then confirm.',
            ],
          },
          {
            title: 'Show only what you changed',
            steps: [
              'Under "Show only", tick "Changed (has an override)". "Clear filters" resets the list.',
            ],
          },
        ],
      },
      changes: {
        title: 'Changes',
        purpose:
          'Every change, newest first: who made it, the old and new value and the task that applied it.',
        tasks: [
          {
            title: 'Revert a change',
            steps: [
              'Type the name in "Parameter name" to narrow the list, if needed.',
              'Select "Revert" on the change. A change that a later one replaced shows "Superseded" and cannot be reverted.',
              'Check the preview and confirm.',
            ],
          },
        ],
      },
      time: {
        title: 'Time',
        purpose:
          'The clock and time zone of every server, how far each clock is from the others, and the time zones of the databases.',
        tasks: [
          {
            title: 'Set the cluster time zone',
            steps: ['Under "Cluster time zone", enter the "Time zone" and select "Apply".'],
          },
          {
            title: 'Set the time zone of one database',
            steps: [
              'Under "Time zone of each database", select "Change" on the database row and confirm.',
            ],
            links: [{ label: 'Open Databases', to: { name: 'databases' } }],
          },
        ],
        terms: [
          {
            term: 'Clock difference',
            meaning:
              'An estimate with its uncertainty. KingresDB does not set the system clock; see "What to do about a clock that differs".',
          },
        ],
      },
      extensions: {
        title: 'Extensions',
        purpose:
          'Shows whether the libraries of the two extensions are preloaded on each server. This tab only reads.',
        tasks: [
          {
            title: 'Change the preload list',
            steps: ['Open the Preload tab of the Extensions page; the list is changed there.'],
            links: [
              {
                label: 'Open Extensions: Preload',
                to: { name: 'extensions', query: { tab: 'preload' } },
              },
            ],
          },
        ],
      },
    },
  },
}

export default help
