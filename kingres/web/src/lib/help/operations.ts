// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Help for the pages about keeping and protecting data: Backup, Ledger and Security.
import type { HelpMap } from './types'

const help: HelpMap = {
  backup: {
    purpose: [
      'Backup keeps a copy of your data outside the servers, together with the stream of changes (the WAL archive) that lets you go back to a chosen point in time.',
      'From here you switch backup on, add a place to store the backups (a repository), take backups, set schedules and restore points, and plan and run a restore.',
    ],
    before: [
      'Reading the page needs the role kingres_readonly. Taking a backup, probing a repository, verifying and starting a restore need kingres_ops. Switching backup on or off, repositories, keys, retention and settings need kingres_admin. A button your role may not use is disabled and says which role is needed.',
      'Backup must be switched on first. While it is off only the Overview and Settings tabs answer, and the other tabs stay empty.',
      'A repository must exist before backup can be switched on; the dialog lets you add one.',
    ],
    tasks: [
      {
        title: 'Set up backup for the first time',
        steps: [
          'On the Overview tab, follow the guide "Set up backup": Switch backup on, Repository, Schedule, First backup, Restore check.',
          'Choose "Switch backup on" and add a repository in the dialog.',
          'Archiving needs a restart of the instances; the console offers it with "Restart these instances now" and never does it by itself.',
          'Add a schedule, take the first backup and then run the restore check.',
        ],
      },
      {
        title: 'Take a backup now',
        steps: [
          'Open the Backups tab and choose "Take a backup".',
          'Pick the Kind: Incremental or Full.',
          'Choose "Start the backup" and follow it on the Tasks page.',
        ],
        links: [{ label: 'Open Tasks', to: { name: 'tasks' } }],
      },
      {
        title: 'Restore data',
        steps: [
          'Open the Restore tab.',
          'Under What, choose one table, one database, a group that lost every copy, or the whole cluster.',
          'Under Back to, choose a restore point (or a time, when the cluster has one group only).',
          'Choose "Make the plan" and read the plan: what is restored and what is lost.',
          'Start it with the button at the end of the plan ("Restore under the new name", "Restore the group" or "Restore the cluster").',
        ],
      },
    ],
    terms: [
      {
        term: 'Repository',
        meaning:
          'The place where backups and the WAL archive are stored: a directory or an S3-compatible bucket.',
      },
      {
        term: 'WAL archive',
        meaning:
          'The continuous stream of changes saved next to the backups. It lets a restore stop at any chosen moment.',
      },
      {
        term: 'Full and incremental',
        meaning:
          'A full backup copies everything. An incremental one copies only what changed since its parent.',
      },
      {
        term: 'Restore point',
        meaning:
          'A named moment, taken at the same time on every group, that a restore can go back to.',
      },
      {
        term: 'Retention',
        meaning:
          'The rules for how many backups and how many days of WAL are kept before old ones expire.',
      },
    ],
    learnMore: [
      { label: 'Operator guide: backups and restore', file: 'operator-guide.md' },
      { label: 'Limitations', file: 'limitations.md' },
    ],
    defaultTab: 'overview',
    tabs: {
      overview: {
        title: 'Overview',
        purpose:
          'Shows whether backup and archiving are on, the state of each instance, and the set-up guide until all steps are done.',
        tasks: [
          {
            title: 'Switch backup on',
            steps: [
              'Choose "Switch backup on" (kingres_admin).',
              'Add or choose a repository in the dialog.',
              'When the page says instances need a restart, choose "Restart these instances now" and acknowledge the downtime.',
            ],
          },
        ],
      },
      repositories: {
        title: 'Repositories',
        purpose:
          'Where backups are stored. Each row shows the directory, its state, the keys and the last probe.',
        before: [
          'Backup must be on. Changing a repository needs kingres_admin; Probe needs kingres_ops.',
        ],
        tasks: [
          {
            title: 'Add a repository',
            steps: [
              'Choose "Add a repository".',
              'Under "Where it is", pick a directory or an S3-compatible bucket and fill in the fields.',
              'For a bucket, the keys are asked for at once ("Set the keys").',
              'Choose "Probe" on the row to check that it can be reached.',
            ],
          },
          {
            title: 'Control how long backups are kept',
            steps: [
              'On the row, choose "Retention policy" and set the numbers (Full backups kept, Days a chain is kept, and so on).',
              'Choose "Retention plan" to see what is Kept and what Would go.',
              'Choose "Expire now" to apply it.',
            ],
          },
        ],
      },
      archive: {
        title: 'Archive',
        purpose:
          'Shows, for each group, the newest archived WAL segment, its timelines and any gaps. A gap means a restore cannot pass that point.',
      },
      backups: {
        title: 'Backups',
        purpose:
          'The list of backups with label, kind, parent, state, size and where they are stored.',
        before: ['A repository must exist. Taking a backup needs kingres_ops.'],
        tasks: [
          {
            title: 'Take or check a backup',
            steps: [
              'Choose "Take a backup", pick Incremental or Full, then "Start the backup".',
              'To prove a backup is usable, choose "Verify now" on its row and pick How far to verify.',
              'If the list looks out of date, choose "Read the catalogue again" (kingres_admin).',
            ],
          },
        ],
      },
      schedules: {
        title: 'Schedules and restore points',
        purpose:
          'Schedules start backups or restore points by the clock. Restore points are the named moments a restore can go back to.',
        tasks: [
          {
            title: 'Add a schedule',
            steps: [
              'Under Schedules choose "Add a schedule".',
              'Enter a Name, "What it starts", "When (cron)" and the Time zone.',
              'Keep the schedule on and save.',
            ],
          },
          {
            title: 'Take a restore point now',
            steps: ['Under Restore points choose "Take a restore point" and give it a name.'],
          },
        ],
      },
      restore: {
        title: 'Restore',
        purpose:
          'Plans and runs a restore of a table, a database, a group or the whole cluster. A plan comes first and changes nothing.',
        before: [
          'Starting a restore needs kingres_ops. A table or database is restored under a new name, so the original is untouched.',
        ],
        tasks: [
          {
            title: 'Plan and start a restore',
            steps: [
              'Under What pick what to restore; for a table or database fill in Database or "Table (schema.table)".',
              'Pick "Back to": a restore point, a time or the end of the archive.',
              'Choose "Make the plan" and read the refusals and notes.',
              'Choose the start button and confirm.',
            ],
          },
        ],
      },
      settings: {
        title: 'Settings',
        purpose: 'The backup settings of one group, edited as JSON. Meant for advanced changes.',
        before: ['Needs kingres_admin.'],
        tasks: [
          {
            title: 'Change the settings of a group',
            steps: ['Pick the Group.', 'Edit "Settings of the group (JSON)".', 'Choose "Save".'],
          },
        ],
      },
    },
  },

  ledger: {
    purpose: [
      'The ledger keeps a tamper-evident history of the tables you turn it on for: every change is chained by hashes, so an altered or removed row can be detected.',
      'This page shows the state of the chains of one database, checks them, makes digests, sends proofs of them to places outside the cluster (anchors, witnesses, a notary), and manages the signing and publication.',
    ],
    before: [
      'Choose the database first (the Database list at the top). The page lists only databases that use the ledger; if none does, turn it on in the database first.',
      'Reading needs kingres_readonly. Starting a verification, a digest or a bundle needs kingres_ops. Targets, witnesses, the notary, keys, signing and publication need kingres_admin.',
    ],
    tasks: [
      {
        title: 'Turn the ledger on for a database',
        steps: [
          'Open the database page.',
          'Choose "Turn on the ledger" (or enable it for a table there).',
          'Come back here and pick the database.',
        ],
        links: [{ label: 'Open Databases', to: { name: 'databases' } }],
      },
      {
        title: 'Check that nothing was changed',
        steps: [
          'On the Overview tab, under Verification pick what to check: "Since last verified block" or "Everything from the first block".',
          'Choose "Start verification" and read the Findings.',
        ],
      },
      {
        title: 'Make the evidence hold outside the cluster',
        steps: [
          'On the Digests tab choose "Generate digest".',
          'Add an anchor target on the Anchoring tab, so digests are stored elsewhere.',
          'Optionally add a witness (Witnesses tab).',
        ],
        links: [
          { label: 'Anchoring tab', to: { name: 'ledger', query: { tab: 'anchoring' } } },
          { label: 'Witnesses tab', to: { name: 'ledger', query: { tab: 'witnesses' } } },
        ],
      },
    ],
    terms: [
      {
        term: 'Chain',
        meaning:
          'The blocks of a ledger table, each holding the hash of the one before. Changing old data breaks the chain.',
      },
      { term: 'Digest', meaning: 'A summary hash of the heads of all chains at one moment.' },
      {
        term: 'Anchor',
        meaning:
          'A digest stored in a place the cluster does not control, so it cannot rewrite it.',
      },
      { term: 'Witness', meaning: 'An independent service that cosigns the digests.' },
      {
        term: 'Notary',
        meaning:
          'A node that keeps one log of aggregate checkpoints for several clusters or nodes.',
      },
      { term: 'Signing key', meaning: 'The key the cluster signs its blocks and events with.' },
      {
        term: 'Divergence',
        meaning: 'A chain that no longer matches what was recorded; an admin must acknowledge it.',
      },
    ],
    learnMore: [
      { label: 'Operator guide: ledger, anchoring and the verifier', file: 'operator-guide.md' },
      { label: 'Limitations', file: 'limitations.md' },
    ],
    defaultTab: 'overview',
    tabs: {
      overview: {
        title: 'Overview',
        purpose:
          'The status of the chosen database: publication and anchoring state, the chains and their latest blocks, and the verification.',
        tasks: [
          {
            title: 'Verify the chains',
            steps: [
              'Under Verification choose what to check.',
              'Choose "Start verification".',
              'Read the Findings; a chain that diverged is listed under "Chains that diverged" (kingres_admin: "Acknowledge...").',
            ],
          },
        ],
      },
      digests: {
        title: 'Digests',
        purpose:
          'Digests of the ledger, aggregate checkpoints, and the proof that one removed row was in the chain.',
        tasks: [
          {
            title: 'Generate a digest',
            steps: [
              'Choose "Generate digest".',
              'Read it in the table: generated time, chain heads, aggregate hash and anchors.',
            ],
          },
          {
            title: 'Package evidence for an auditor',
            steps: ['Choose "Create a bundle".', 'Download it when it is ready.'],
          },
          {
            title: 'Prove a row existed',
            steps: [
              'Under "Row inclusion proof" fill in Schema and the transaction id of the removed version.',
              'Choose "Look up proof". If no digest covers it yet, use "Generate digest and ask again".',
            ],
          },
        ],
      },
      anchoring: {
        title: 'Anchoring',
        purpose:
          'Where digests are stored outside the cluster, and the records of what was stored.',
        before: [
          'Adding a target needs kingres_admin. How often anchoring runs is set under Settings.',
        ],
        tasks: [
          {
            title: 'Add an anchor target',
            steps: [
              'Choose "Add a target".',
              'Give it a Name and fill in the fields of its kind.',
              'Choose "Test" on its row to check that it works.',
              'Use "Turn on" or "Turn off" to switch it.',
            ],
            links: [
              { label: 'Settings: anchoring', to: { name: 'settings', hash: '#settings-anchor' } },
            ],
          },
        ],
      },
      witnesses: {
        title: 'Witnesses',
        purpose:
          'Independent services that cosign digests. The table shows the newest cosignature and how far each one is behind.',
        tasks: [
          {
            title: 'Add a witness',
            steps: [
              'Choose "Add a witness".',
              'Fill in Name, Submission address, Monitoring address, Verifier key and Operator.',
              'Use "Change the settings" for the policy (maximum age, maximum skew).',
            ],
          },
        ],
      },
      notary: {
        title: 'Notary',
        purpose:
          'Whether this cluster sends aggregate checkpoints to a notary, and the state of that log.',
        tasks: [
          {
            title: 'Switch the notary on or off',
            steps: [
              'Choose "Turn on" (or "Turn off") at the top of the tab.',
              'Check the Process line and the sizes here and at the notary.',
            ],
          },
        ],
      },
      clients: {
        title: 'Client keys',
        purpose:
          'Public keys of applications that sign their own rows, and the signature policy of each table.',
        tasks: [
          {
            title: 'Register a client key',
            steps: [
              'Pick the Database.',
              'Choose "Register a key" and give the key id and public key.',
            ],
          },
          {
            title: 'Require signed rows',
            steps: [
              'Under "Signature policy of the tables" choose "Require signatures..." on the table.',
            ],
          },
        ],
        before: ['If the ledger extension is old, "Upgrade the extension" is offered first.'],
      },
      signing: {
        title: 'Signing',
        purpose:
          'The keys the cluster signs with, which servers hold them, and the trust file that auditors use.',
        tasks: [
          {
            title: 'Create or rotate the signing key',
            steps: [
              'Choose "Create the first key" the first time.',
              'Later choose "Rotate the key".',
              'Choose "Download trust file" and keep it outside the cluster.',
            ],
          },
        ],
      },
      publication: {
        title: 'Publication',
        purpose:
          'Publishes checkpoints at a public address so anyone can audit the ledger. Read "What the publication reveals" before turning it on.',
        tasks: [
          {
            title: 'Turn publication on',
            steps: [
              'Fill in Origin prefix, Public URL and "Checkpoint interval in seconds".',
              'Choose "Save the settings", then "Turn publication on".',
              'Under "Addresses for auditors", use Copy to share the addresses.',
            ],
          },
        ],
      },
    },
  },

  security: {
    purpose: [
      'Security holds who can sign in, what they can do, which networks may connect, and the record of what was done.',
      'Each tab is shown only if your role may read it.',
    ],
    before: [
      'Most tabs need kingres_admin; Stored secrets needs kingres_ops. A tab you cannot read is not shown, and the first one you can read opens.',
      'Network rules are written to every server. Check them before applying: a wrong rule can lock you out.',
    ],
    tasks: [
      {
        title: 'Create an account',
        steps: [
          'Open the Roles tab.',
          'Choose "Create role".',
          'Fill in Name, the cluster roles and "Member of", then save.',
        ],
        links: [{ label: 'Roles tab', to: { name: 'security', query: { tab: 'roles' } } }],
      },
      {
        title: 'Allow a network',
        steps: [
          'Open the Network access tab.',
          'Choose "Add rule" and fill in the users, address and method.',
          'Choose "Review and apply".',
        ],
        links: [
          { label: 'Network access tab', to: { name: 'security', query: { tab: 'network' } } },
        ],
      },
      {
        title: 'See who did what',
        steps: ['Open the Audit log tab.', 'Filter by Actor, Action or Outcome.'],
        links: [{ label: 'Audit log tab', to: { name: 'security', query: { tab: 'audit' } } }],
      },
    ],
    terms: [
      {
        term: 'Cluster role',
        meaning:
          'A built-in level: kingres_stats, kingres_readonly, kingres_ops, kingres_admin; each includes the one before.',
      },
      {
        term: 'Escrow',
        meaning:
          'A sealed copy of the certificate authority key kept on servers so it survives losing one.',
      },
    ],
    learnMore: [
      { label: 'Operator guide: security notes', file: 'operator-guide.md' },
      { label: 'Credential store', file: 'credential-store.md' },
    ],
    tabs: {
      roles: {
        title: 'Roles',
        purpose: 'The accounts of the cluster, with their sign-in state and cluster roles.',
        tasks: [
          {
            title: 'Change or disable an account',
            steps: [
              'Search with "Search roles".',
              'Choose "Edit" to change it, or the disable button on the row.',
              '"Drop" removes it, and asks you to confirm.',
            ],
          },
        ],
      },
      access: {
        title: 'Access',
        purpose:
          'Who may do what in a database, shown per object, and templates that grant access to a role in one step.',
        tasks: [
          {
            title: 'Give a role access to a database',
            steps: [
              'Pick the Database and the Role.',
              'Choose a template (for example Database owner).',
              'Apply it and confirm.',
            ],
          },
        ],
      },
      network: {
        title: 'Network access',
        purpose:
          'The rules that decide which addresses may connect, to which databases, as which users, and with which method.',
        tasks: [
          {
            title: 'Change the rules',
            steps: [
              'Edit a rule or choose "Add rule".',
              'Choose "Review and apply" and confirm "Apply on all servers".',
              '"Discard changes" drops what you edited.',
              'Check "Applied revision per server" shows the same result everywhere.',
            ],
          },
        ],
      },
      ca: {
        title: 'Certificate authority',
        purpose:
          'Keeps sealed copies of the certificate authority key, so losing the server that holds it does not lose the cluster certificates.',
        tasks: [
          {
            title: 'Switch escrow on, rotate or off',
            steps: [
              'Choose "Switch escrow on".',
              'Later "Rotate escrow keys" renews the keys.',
              '"Switch escrow off" stops it.',
            ],
          },
        ],
      },
      secrets: {
        title: 'Stored secrets',
        purpose:
          'The secrets KingresDB keeps for other systems (their owner, active and staged generations, and which servers hold them), and the root key of a server.',
        before: ['Needs kingres_ops.'],
        tasks: [
          {
            title: 'Rotate a secret',
            steps: [
              'Find it in the table.',
              'Use the action on its row to stage a new generation, then confirm it.',
              'For the root key use "Root key of a server".',
            ],
          },
        ],
      },
      audit: {
        title: 'Audit log',
        purpose:
          'A record of actions taken through the console and the API: who, where from, what, on which resource and with what outcome.',
        tasks: [
          {
            title: 'Find an event',
            steps: [
              'Fill in Actor, Action or Outcome (Success, Failure, Denied).',
              'Read the matching rows.',
            ],
          },
        ],
      },
    },
  },
}

export default help
