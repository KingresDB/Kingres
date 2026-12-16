// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Contract 0.4.0 added alert kinds (ledgerPendingTooOld, versionMismatch, certificateExpiring), the task
// kind replicate.apply and the inconsistency kind `other`. Each has words; an unknown future kind is
// shown as sent, as text.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { alertKindLabel, taskKindLabel, ALERT_KIND_LABEL, TASK_KIND_LABEL } from '@/lib/status'
import { renderApp } from './helpers'

describe('labels', () => {
  it('has words for the kinds added in 0.4.0', () => {
    for (const k of ['ledgerPendingTooOld', 'versionMismatch', 'certificateExpiring'])
      expect(alertKindLabel(k)).not.toBe(k)
    expect(taskKindLabel('replicate.apply')).not.toBe('replicate.apply')
    // 16 in 0.4.0, plus certificateRenewalFailed (0.5.0), replicationPending (0.6.0) and, in 0.7.0, leaseLost,
    // groupWithoutSynchronousStandby and groupUnderReplicated.
    // 0.10.0 added seven for failover: failoverNeedsDecision, failoverBlocked, failoverDataLoss, splitPromotion,
    // oldPrimaryRunning, oldPrimaryNotStopped and oldPrimaryNotRebuilt: 29.
    // 0.11.0 added nine for the ledger of phase 7: ledgerNotAnchored, ledgerAnchorBehind, ledgerAnchorFailed,
    // ledgerAnchorConflict, ledgerChainDiverged, ledgerGroupUnread, ledgerPublicationBehind, ledgerSignerUnavailable and
    // ledgerDigestOverdue: 38.
    // 0.13.0 added certificateAuthorityUnavailable: 39.
    // 0.15.0 added rebalanceFailed: 40; 0.17.0 added partitionsAheadLow and partitionPolicyFailed: 42; 0.19.0 and 0.24.0 added transferStagingLow and extensionSchemaUntrusted: 44; 0.30.0 added extensionSkipped: 45.
    // 0.35.0 added extensionDiffers, extensionUnmanaged and preloadDiffers: 48.
    // 0.36.0 added ledgerPublicationAltered and ledgerPublicationUnreadable: 50.
    // 0.39.0 added upgradeAvailable, upgradeStopped, releaseKeyPending, upgradeHelperMissing and clusterMixed: 55.
    // 0.40.0 added eight of phase 16: 63.
    // 0.41.0 added warmTableBelowTarget, warmBudgetExceeded, warmupFailing, walMoveIncomplete and walDirectoryUnrecognised: 68; 0.43.0 added eight alert kinds of the credential store: 76.
    // 0.44.0 added trustedOwnerMissing: 77.
    // 0.49.0 added archiveBehind, archiveBehindCritical, archiveFailing, archiveWalDiskLow, archiveStuck, summarizerBehind, summarizerBehindCritical, summarizerOnStandby, summarizerStopped, archiveAbandoned and backupRestartPending (11); restorePointFailing; keySheetUnchecked; backupOverdue, repositoryFull, restoreNeedsAttention, restoreRunning and noVerifiedBackup (5): 18 kinds, 95.
    // 0.50.0 (phase 23) added six: cloneOverDeadline, databaseClosedStale, snapshotIncomplete, snapshotExpiring, snapshotSpaceHigh and snapshotKeptStateOld: 101.
    // Phase 8 (0.51.0, the ledger line and atomic visibility) added 7 ledger kinds (ledgerWitnessRefused, ledgerWitnessBelowThreshold, ledgerWitnessStale, ledgerEpochStartFrozen and the three of the notary) and eight of atomic visibility: 101 + 15 = 116.
    // Phase 24 (live transfer, revision 0.52.0) added fifteen: the eight of the outgoing push, six of the slots and the structure, and liveTransferSequencesFailed: 116 + 15 = 131.
    // Phase 25 (revision 0.56.0) added eighteen alert kinds of the mirror: 131 + 18 = 149.
    // The release of 0.5.0 took four of those out again (mirrorDiverged, cdcSourceLag, cdcDriverMissing and cdcDriverDiffers did nothing): 145,
    // then archiveAwaitingGroup (an instance whose archive waits for its group): 146,
    // then systemMigrationPending (0.57.0, release 0.5.1: a server whose system database has migrations that are not applied): 147,
    // which is the number of kinds that AlertKind lists in the contract (the type of ALERT_KIND_LABEL makes the two agree).
    expect(Object.keys(ALERT_KIND_LABEL)).toHaveLength(147)
    // 18 in 0.4.0, plus the two certificate kinds (0.5.0), standby.reconcile (0.7.0), config.apply and config.restart (0.8.0).
    // 0.11.0 added eight: ledger.key.create, .rotate, .retire, .revoke, .distribute, ledger.bundle.create, ledger.epoch.start
    // and ledger.upgrade: 31.
    // 0.14.0 added table.undistribute, table.alter and table.partition: 34.
    // 0.15.0 added bucket.split, schema.distribute, schema.move and schema.undistribute: 38; 0.17.0 added database.approximateAggregates, table.setStorage and partition.maintain: 41; 0.19.0 added table.export and table.import: 43; transferStagingLow: 43 alert kinds; 0.24.0 added extensionSchemaUntrusted: 44 alert kinds; 0.29.0 added database.export and archive.validate: 45 task kinds; 0.30.0 added database.import: 46 task kinds.
    // 0.35.0 added extension.install, extension.update, extension.remove, preload.update and preload.check: 51.
    // 0.38.0 added cluster.upgrade and upgrade.fetch: 53.
    // 0.40.0 added the three ldapSecret kinds: 56.
    // 0.41.0 added memory.run, memory.apply, warmup.install and wal.move: 60.
    // 0.43.0 added secret.rekey: 61.
    // 0.46.0 added database.adopt: 62.
    // 0.48.0 added cluster.upgrade.image: 63.
    // 0.49.0 added backup.run, backup.expire, backup.repository.probe, backup.verify, backup.restorepoint, backup.catalog.rebuild, backup.enable and backup.disable (8); backup.restore.table and backup.restore.database (2); backup.restore.instance, backup.restore.cluster, backup.restore.rollback and backup.restore.cleanup (4); backup.repository.credentials (1): 15 kinds, 78.
    // 0.50.0 (phase 23) added database.reopen, database.clone and the three database and three table snapshot kinds (8): 86.
    // 0.51.0 (phase 8) added atomicVisibility.setMode: 87.
    // Phase 24 (revision 0.52.0) added the six kinds of the live transfer: 87 + 6 = 93.
    // Phase 25 (revision 0.56.0) added the twelve kinds of the mirror: 93 + 12 = 105.
    expect(Object.keys(TASK_KIND_LABEL)).toHaveLength(105)
  })
  it('shows an unknown kind as sent', () => {
    expect(alertKindLabel('somethingNew')).toBe('somethingNew')
    expect(taskKindLabel('x.y')).toBe('x.y')
  })
})

describe('Alerts page', () => {
  it('names a certificateExpiring alert in words', async () => {
    mockServer.use(
      http.get('*/api/v1/alerts', () =>
        HttpResponse.json({
          items: [
            {
              id: 99,
              kind: 'certificateExpiring',
              severity: 'warning',
              state: 'open',
              title: 'Certificate of 10.0.0.13 expires in 9 days',
              message: 'Replace it.',
              serverId: '10.0.0.13',
              databaseName: null,
              raisedAt: '2026-11-15T00:00:00Z',
            },
          ],
          nextCursor: null,
        }),
      ),
    )
    await renderApp('/alerts')
    expect(await screen.findByText('Server certificate expiring')).toBeInTheDocument()
  })
})
