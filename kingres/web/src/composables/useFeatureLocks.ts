// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The feature locks of a database for the pages that have actions an extension can lock (contract 0.35.0). `reason(action)` is
// the text to show next to a disabled action, or an empty text when the action is free. A feature set that cannot be read
// (an older server, a failed read) locks nothing: the SQL level is the guard, so the button is a courtesy, never the rule.
import { computed, toValue, type MaybeRefOrGetter } from 'vue'
import { useFeatureSet } from '@/api/queries'
import {
  actionLockText,
  actionUnknownText,
  FEATURE_OF_ACTION,
  featureLock,
  featureLocks,
  unknownFeatures,
  type LockedAction,
} from '@/lib/extensions'
import type { Remedy } from '@/lib/remedies'

export function useFeatureLocks(database: MaybeRefOrGetter<string>) {
  const set = useFeatureSet(database)
  const locks = computed(() => featureLocks(set.data.value))
  const unknown = computed(() => unknownFeatures(set.data.value))
  const reason = (action: LockedAction): string => actionLockText(set.data.value, action)
  /** Only the "could not be checked" part: for an action that a lock does not stop but an unknown use still does. */
  const unknownReason = (action: LockedAction): string => actionUnknownText(set.data.value, action)
  /**
   * The step that lifts a lock: switch the extension that holds it off, in the Extensions tab of the database (only for a
   * role that may remove an extension; give it to a RemedyLink next to the disabled action). Null when the action is not locked.
   */
  const remedy = (action: LockedAction): Remedy | null => {
    const lock = featureLock(set.data.value, FEATURE_OF_ACTION[action])
    if (!lock) return null
    return {
      label: `Switch ${lock.extension} off`,
      to: { name: 'database', params: { name: toValue(database) }, query: { tab: 'extensions' } },
      op: 'removeDatabaseExtension',
    }
  }
  return { set, locks, unknown, reason, unknownReason, remedy }
}
